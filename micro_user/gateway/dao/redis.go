package dao

import (
	"context"
	"fmt"
	"os"

	"github.com/redis/go-redis/v9"
)

var RDB *redis.Client

func InitRedis(ctx context.Context) error {
	client := redis.NewClient(&redis.Options{
		Addr:                  os.Getenv("redis.Addr"),
		Password:              os.Getenv("redis.pwd"),
		ContextTimeoutEnabled: true,
	})
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return fmt.Errorf("连接 Redis: %w", err)
	}
	RDB = client
	return nil
}
