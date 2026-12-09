package dao

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"testing"
	"time"

	"micro_user/gateway/model"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func TestClaimPostVoteSyncTasksConcurrent(t *testing.T) {
	dsn := os.Getenv("TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("设置 TEST_MYSQL_DSN 以运行 MySQL 集成测试")
	}

	// 只创建和清理本次测试的任务表。
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{
		NamingStrategy: schema.NamingStrategy{
			TablePrefix: "test_vote_" + strings.ToLower(rand.Text()) + "_",
		},
	})
	if err != nil {
		t.Fatalf("连接测试 MySQL: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("获取 MySQL 连接池: %v", err)
	}
	previousDB := DB
	DB = db
	t.Cleanup(func() {
		DB = previousDB
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := db.WithContext(cleanupCtx).Migrator().DropTable(&model.PostVoteSyncTask{}); err != nil {
			t.Errorf("清理测试任务表: %v", err)
		}
		if err := sqlDB.Close(); err != nil {
			t.Errorf("关闭测试 MySQL 连接池: %v", err)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.WithContext(ctx).AutoMigrate(&model.PostVoteSyncTask{}); err != nil {
		t.Fatalf("创建测试任务表: %v", err)
	}
	now := time.Now()
	seed := []model.PostVoteSyncTask{
		{PostID: 1, UserID: 1, ReTime: now.Add(-2 * time.Minute)},
		{PostID: 2, UserID: 1, ReTime: now.Add(-time.Minute)},
	}
	if err := db.WithContext(ctx).Create(&seed).Error; err != nil {
		t.Fatalf("写入两条到期任务: %v", err)
	}

	type pauseClaimKey struct{}
	workerACtx := context.WithValue(ctx, pauseClaimKey{}, true)
	workerAHoldsLock := make(chan struct{})
	resumeCtx, resumeWorkerA := context.WithCancel(ctx)
	defer resumeWorkerA()
	// Claim 进入 UPDATE 时，前面的 SELECT FOR UPDATE 已经锁住任务行。
	if err := db.Callback().Update().Before("gorm:update").Register("test:pause_first_claim", func(tx *gorm.DB) {
		if tx.Statement.Context.Value(pauseClaimKey{}) == true {
			close(workerAHoldsLock)
			<-resumeCtx.Done()
		}
	}); err != nil {
		t.Fatalf("注册测试同步点: %v", err)
	}

	const lease = 30 * time.Second
	const firstToken = "worker-a"
	const secondToken = "worker-b"
	var firstTasks []model.PostVoteSyncTask
	var firstErr error
	workerADone := make(chan struct{})
	go func() {
		defer close(workerADone)
		firstTasks, firstErr = ClaimPostVoteSyncTasks(workerACtx, 1, lease, firstToken)
	}()
	defer func() {
		resumeWorkerA()
		<-workerADone
	}()
	select {
	case <-workerAHoldsLock:
	case <-workerADone:
		t.Fatalf("Worker A 在持锁前结束: %v", firstErr)
	case <-ctx.Done():
		t.Fatalf("等待 Worker A 持锁: %v", ctx.Err())
	}

	workerBCtx, cancelWorkerB := context.WithTimeout(ctx, 3*time.Second)
	secondTasks, secondErr := ClaimPostVoteSyncTasks(workerBCtx, 1, lease, secondToken)
	cancelWorkerB()
	resumeWorkerA()
	<-workerADone
	if firstErr != nil || secondErr != nil {
		t.Fatalf("并发领取失败，A: %v，B: %v", firstErr, secondErr)
	}
	if len(firstTasks) != 1 || firstTasks[0].TaskID != seed[0].TaskID {
		t.Fatalf("Worker A 应领第一条任务 %d，结果: %+v", seed[0].TaskID, firstTasks)
	}
	if len(secondTasks) != 1 || secondTasks[0].TaskID != seed[1].TaskID {
		t.Fatalf("Worker B 应跳过第一条锁定任务并领到 %d，结果: %+v", seed[1].TaskID, secondTasks)
	}

	var stored []model.PostVoteSyncTask
	if err := db.WithContext(ctx).Order("task_id").Find(&stored).Error; err != nil {
		t.Fatalf("查询领取后的任务: %v", err)
	}
	if len(stored) != 2 || stored[0].ClaimToken != firstToken || stored[1].ClaimToken != secondToken {
		t.Fatalf("两条任务应保留各自的领取令牌，结果: %+v", stored)
	}
	remaining, err := ClaimPostVoteSyncTasks(ctx, 2, lease, "worker-c")
	if err != nil || len(remaining) != 0 {
		t.Fatalf("租约内的任务不可再次领取，结果: %+v，错误: %v", remaining, err)
	}
}
