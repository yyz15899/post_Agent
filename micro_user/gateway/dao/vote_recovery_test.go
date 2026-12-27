package dao

import (
	"math/rand/v2"
	"micro_user/gateway/model"
	"os"
	"strconv"
	"testing"

	"github.com/redis/go-redis/v9"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func TestVoteRecoversMissingDetails(t *testing.T) {
	dsn, addr := os.Getenv("TEST_MYSQL_DSN"), os.Getenv("TEST_REDIS_ADDR")
	if dsn == "" || addr == "" {
		t.Skip("设置 TEST_MYSQL_DSN 和 TEST_REDIS_ADDR 以运行投票恢复集成测试")
	}
	// 临时表和负数帖子 ID 只用于本次测试，清理时不删除共享的总分 ZSet。
	suffix := 1 + rand.Int64N(1<<62)
	postID := -suffix
	pid := strconv.FormatInt(postID, 10)
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{
		NamingStrategy: schema.NamingStrategy{TablePrefix: "test_" + strconv.FormatInt(suffix, 10) + "_"},
	})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.AutoMigrate(&model.PostVote{}); err != nil {
		t.Fatal(err)
	}
	defer db.Migrator().DropTable(&model.PostVote{})

	client := redis.NewClient(&redis.Options{Addr: addr, Password: os.Getenv("TEST_REDIS_PASSWORD")})
	defer client.Close()
	oldDB, oldRDB := DB, RDB
	DB, RDB = db, client
	defer func() { DB, RDB = oldDB, oldRDB }()
	ctx := t.Context()
	users, versions := keyPostVotedZSetPre+pid, keyVoteVersion+pid
	defer client.Del(ctx, users, versions, keyPostVoteRestoreLockPre+pid)
	defer client.ZRem(ctx, keyVoteNumZSet, pid)

	queries := 0
	if err := db.Callback().Query().After("gorm:query").Register("test:count_snapshots", func(*gorm.DB) {
		queries++
	}); err != nil {
		t.Fatal(err)
	}
	checkVote := func(uid int64, direction int, version int64, wantScore float64, wantQueries int) {
		t.Helper()
		if err := Vote(ctx, uid, postID, direction, version); err != nil {
			t.Fatal(err)
		}
		score, err := client.ZScore(ctx, keyVoteNumZSet, pid).Result()
		if err != nil || score != wantScore || queries != wantQueries {
			t.Fatalf("总分=%v，快照查询=%d，期望总分=%v，快照查询=%d，err=%v", score, queries, wantScore, wantQueries, err)
		}
	}

	if err := RestorePostVoteCache(ctx, postID); err != nil {
		t.Fatal(err)
	}
	vote := model.PostVote{PostID: postID, UserID: 1, Direction: 1, Version: 1}
	if err := db.Create(&vote).Error; err != nil {
		t.Fatal(err)
	}
	checkVote(1, 1, 1, 1, 1)
	if err := client.Del(ctx, users, versions).Err(); err != nil {
		t.Fatal(err)
	}
	checkVote(1, 1, 1, 1, 2) // 旧票重放，只能从 MySQL 重建一次
	if err := db.Model(&vote).Updates(model.PostVote{Direction: -1, Version: 2}).Error; err != nil {
		t.Fatal(err)
	}
	checkVote(1, -1, 2, -1, 2)
	checkVote(1, 1, 1, -1, 2)
	if err := db.Create(&model.PostVote{PostID: postID, UserID: 2, Direction: 1, Version: 1}).Error; err != nil {
		t.Fatal(err)
	}
	checkVote(2, 1, 1, 0, 2) // 真正的新用户无需回源

	// 只丢掉同一人的两个字段，其他用户还在，两份明细的用户数仍然相等。
	if err := client.ZRem(ctx, users, "1").Err(); err != nil {
		t.Fatal(err)
	}
	if err := client.HDel(ctx, versions, "1").Err(); err != nil {
		t.Fatal(err)
	}
	checkVote(1, 1, 1, 0, 3) // 快照里的版本 2 必须胜过迟到的版本 1
	checkVote(1, -1, 2, 0, 3)
}
