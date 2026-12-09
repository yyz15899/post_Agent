package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"micro_user/gateway/dao"
	"micro_user/gateway/httphandler"
	"micro_user/gateway/llm"
	"micro_user/gateway/middleware"
	"micro_user/gateway/rag"
	"micro_user/gateway/service"
	"micro_user/internal/telemetry"
	"micro_user/pb"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/joho/godotenv"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {

	if err := godotenv.Load(".env"); err != nil {
		log.Printf("未加载 .env（容器/CI 环境走环境变量）: %v", err)
	}
	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		return errors.New("缺少 JWT_SECRET")
	}
	// grpc地址
	usersvrAddr := os.Getenv("USERSVR_ADDR")
	if usersvrAddr == "" {
		usersvrAddr = "127.0.0.1:8973" // 本地 go run 的默认值
	}

	con, err := grpc.NewClient(usersvrAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("初始化用户服务客户端: %w", err)
	}
	defer con.Close()
	client := pb.NewUserServiceClient(con)

	if err := dao.InitDB(); err != nil {
		return fmt.Errorf("初始化 MySQL: %w", err)
	}
	sqlDB, err := dao.DB.DB()
	if err != nil {
		return fmt.Errorf("获取 MySQL 连接池: %w", err)
	}
	defer sqlDB.Close()

	startupCtx, cancelStartup := context.WithTimeout(ctx, 30*time.Second)
	defer cancelStartup()
	model, err := llm.NewChatModel(startupCtx) // 创建模型
	if err != nil {
		return err
	}

	if err := dao.InitRedis(startupCtx); err != nil {
		return fmt.Errorf("初始化 Redis: %w", err)
	}
	defer dao.RDB.Close()
	milvus, err := rag.NewMilvusClient(startupCtx)
	if err != nil {
		return fmt.Errorf("初始化 Milvus: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := milvus.Close(closeCtx); err != nil {
			log.Printf("关闭 Milvus: %v", err)
		}
	}()
	embedder, err := rag.NewEmbedder(startupCtx)
	if err != nil {
		return fmt.Errorf("初始化向量模型: %w", err)
	}
	indexer, err := rag.NewIndexer(startupCtx, "post_docs", embedder)
	if err != nil {
		return fmt.Errorf("初始化索引器: %w", err)
	}
	retriever, err := rag.NewRetriever(startupCtx, "post_docs", embedder)
	if err != nil {
		return fmt.Errorf("初始化检索器: %w", err)
	}
	tp, err := InitTracer(startupCtx)
	if err != nil {
		return fmt.Errorf("初始化 tracing: %w", err)
	}
	defer func() {
		// serveGateway 结束后再刷新 Worker 和 HTTP 请求留下的 span。
		flushCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := tp.Shutdown(flushCtx); err != nil {
			log.Printf("Trace 刷新失败: %v", err)
			return
		}
		log.Print("Trace 已刷新")
	}()

	monitor := httphandler.NewMonitorHandler()
	postHandler := httphandler.NewPostHandler(monitor.VoteStages)
	agentHandler := httphandler.NewAgentHandler(retriever, model)
	userHandler := httphandler.NewUserHandler(client)
	auth := middleware.AuthInterceptor(client, []byte(secret))

	router := gin.New()
	router.Use(gin.Logger(), gin.Recovery())
	router.POST("/api/signup", userHandler.Signup)
	router.POST("/api/signin", userHandler.Signin)
	router.GET("/api/posts/:id", postHandler.GetPostByID)
	router.GET("/api/posts", postHandler.SearchPosts)
	protected := router.Group("/api", auth)
	protected.POST("/posts/:id/vote", postHandler.VoteTiming(), middleware.TracingSpan(tp.Tracer(telemetry.GatewayName)), postHandler.VotePost)
	protected.GET("/getsc/:pid", postHandler.GetScoreByID)
	protected.GET("/getsc/:pid/user", postHandler.GetMyVote)
	protected.GET("/getinfo", userHandler.GetInfo)
	protected.POST("/posts", postHandler.CreatePost)
	protected.POST("/agent/chat", middleware.Limit(10*time.Second, 3), agentHandler.AgentChat)
	router.GET("/metrics", monitor.CountPendingPostVoteSyncTasks)

	// 监听地址
	listenAddr := os.Getenv("GATEWAY_ADDR")
	if listenAddr == "" {
		listenAddr = "127.0.0.1:8081"
	}
	server := &http.Server{
		Addr:              listenAddr,
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		return fmt.Errorf("监听网关地址: %w", err)
	}
	cancelStartup()
	return serveGateway(ctx, server, listener, func(workerCtx context.Context) {
		var workers sync.WaitGroup
		workers.Go(func() { service.RunPostSyncWorker(workerCtx, indexer) })
		workers.Go(func() { service.RunPostVoteSyncWorker(workerCtx) })
		workers.Wait()
	})
}

func serveGateway(ctx context.Context, server *http.Server, listener net.Listener, runWorkers func(context.Context)) error {
	// HTTP 排空期间保留 Worker，已接收的请求仍可正常提交任务。
	workerCtx, stopWorkers := context.WithCancel(context.Background())
	defer stopWorkers()
	workersDone := make(chan struct{})
	go func() {
		defer close(workersDone)
		runWorkers(workerCtx)
	}()

	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	log.Printf("HTTP 网关监听 %s", listener.Addr())

	var err error
	select {
	case <-ctx.Done():
		log.Print("收到退出信号")
	case listenErr := <-serveErr:
		if !errors.Is(listenErr, http.ErrServerClosed) {
			err = fmt.Errorf("HTTP 服务退出: %w", listenErr)
		}
	}

	// 退出信号已取消 ctx，等待在途请求需要单独的超时上下文。
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	shutdownErr := server.Shutdown(shutdownCtx)
	cancelShutdown()
	if shutdownErr != nil { // 5s后 还有任务没有执行完 直接close强制关机
		err = errors.Join(err, fmt.Errorf("等待 HTTP 请求结束: %w", shutdownErr), server.Close())
	}
	log.Print("HTTP 已关闭")

	stopWorkers() // 前面服务关停后(5s可能没有执行完),通知worker关闭
	workerTimer := time.NewTimer(2 * time.Second)
	defer workerTimer.Stop()
	select {
	case <-workersDone:
		log.Print("Worker 已退出")
	case <-workerTimer.C:
		err = errors.Join(err, errors.New("等待 Worker 退出超时，未完成的投票任务将在租约到期后重新领取"))
	}
	return err
}
