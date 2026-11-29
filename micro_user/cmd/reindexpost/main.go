package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"micro_user/gateway/dao"
	"micro_user/gateway/rag"
	"micro_user/gateway/service"
	"time"

	"github.com/joho/godotenv"
)

func main() {
	postID := flag.Int64("id", 0, "需要补写的帖子 ID")
	flag.Parse()
	if *postID <= 0 || flag.NArg() != 0 {
		flag.Usage()
		log.Fatal("请使用 -id 指定一个正整数帖子 ID")
	}
	// 在 main 处理退出码，reindex 返回前可以执行连接清理。
	if err := reindex(*postID); err != nil {
		log.Fatal(err)
	}
	log.Printf("帖子 %d 已写入 Milvus", *postID)
}

func reindex(postID int64) error {
	if err := godotenv.Load(".env"); err != nil {
		return fmt.Errorf("加载配置: %w", err)
	}
	if err := dao.InitDB(); err != nil {
		return fmt.Errorf("初始化 MySQL: %w", err)
	}
	sqlDB, err := dao.DB.DB()
	if err != nil {
		return fmt.Errorf("获取 MySQL 连接池: %w", err)
	}
	defer sqlDB.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := rag.NewMilvusClient(ctx)
	if err != nil {
		return fmt.Errorf("初始化 Milvus: %w", err)
	}
	defer func() {
		// 补写超时后仍给客户端一次独立的关闭机会。
		closeCtx, cancelClose := context.WithTimeout(context.Background(), time.Second)
		defer cancelClose()
		if err := client.Close(closeCtx); err != nil {
			log.Printf("关闭 Milvus: %v", err)
		}
	}()
	embedder, err := rag.NewEmbedder(ctx)
	if err != nil {
		return fmt.Errorf("初始化向量模型: %w", err)
	}
	indexer, err := rag.NewIndexer(ctx, "post_docs", embedder)
	if err != nil {
		return fmt.Errorf("初始化索引器: %w", err)
	}
	if err := service.ReindexPost(ctx, indexer, postID); err != nil {
		return fmt.Errorf("补写帖子 %d: %w", postID, err)
	}
	return nil
}
