package httphandler

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"micro_user/gateway/dao"
	"micro_user/gateway/model"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func TestVotePostLookup(t *testing.T) {
	dsn, addr := os.Getenv("TEST_MYSQL_DSN"), os.Getenv("TEST_REDIS_ADDR")
	if dsn == "" || addr == "" {
		t.Skip("设置 TEST_MYSQL_DSN 和 TEST_REDIS_ADDR 以运行投票接口集成测试")
	}
	id := 1 + rand.Int64N(1<<62)
	pid := strconv.FormatInt(id, 10)
	prefix := "test_" + pid + "_"
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{
		NamingStrategy: schema.NamingStrategy{TablePrefix: prefix},
	})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	tables := []any{&model.Post{}, &model.PostVote{}, &model.PostVoteSyncTask{}}
	if err := db.AutoMigrate(tables...); err != nil {
		t.Fatal(err)
	}
	defer db.Migrator().DropTable(tables...)
	// 使用和初始化 SQL 相同的 TEXT 类型，详情接口仍须返回完整正文。
	if err := db.Exec("ALTER TABLE " + prefix + "posts MODIFY content TEXT NOT NULL").Error; err != nil {
		t.Fatal(err)
	}
	post := model.Post{Id: id, Author_id: 7, Title: "测试", Content: strings.Repeat("文", 20000)}
	if err := db.Create(&post).Error; err != nil {
		t.Fatal(err)
	}
	client := redis.NewClient(&redis.Options{Addr: addr, Password: os.Getenv("TEST_REDIS_PASSWORD")})
	defer client.Close()
	const scores = "micro_user:post:vote_num"
	if added, err := client.ZAddNX(t.Context(), scores, redis.Z{Member: pid, Score: 1}).Result(); err != nil || added != 1 {
		t.Fatalf("初始化测试帖子总分：added=%d err=%v", added, err)
	}
	defer client.ZRem(t.Context(), scores, pid)
	oldDB, oldRDB := dao.DB, dao.RDB
	dao.DB, dao.RDB = db, client
	defer func() { dao.DB, dao.RDB = oldDB, oldRDB }()

	// 只记录帖子查询，避免把后续的投票表查询当成查存 SQL。
	var lookup string
	if err := db.Callback().Query().After("gorm:query").Register("test:post_lookup", func(tx *gorm.DB) {
		if tx.Statement.Table == prefix+"posts" {
			lookup = tx.Statement.SQL.String()
		}
	}); err != nil {
		t.Fatal(err)
	}
	h := NewPostHandler(nil)
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("user_id", int64(9)) })
	router.POST("/posts/:id/vote", h.VotePost)
	router.GET("/getsc/:pid", h.GetScoreByID)
	router.GET("/getsc/:pid/user", h.GetMyVote)
	router.GET("/posts/:id", h.GetPostByID)
	request := func(ctx context.Context, method, path string) *httptest.ResponseRecorder {
		lookup = ""
		w := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(`{"direction":1}`))
		router.ServeHTTP(w, req)
		return w
	}

	type endpoint struct {
		method, path, ok, missing, dbError, timeout string
	}
	endpoints := []endpoint{
		{"POST", "/posts/ID/vote", `{"msg":"投票成功"}`, `{"msg":"请输入正确的postid"}`, `{"msg":"服务繁忙"}`, `{"msg":"上下文超时关闭"}`},
		{"GET", "/getsc/ID", `{"vote_num":1}`, `{"msg":"帖子不存在"}`, `{"msg":"查询失败"}`, `{"msg":"查询超时"}`},
		{"GET", "/getsc/ID/user", `{"direction":1}`, `{"msg":"帖子不存在"}`, `{"msg":"查询失败"}`, `{"msg":"查询超时"}`},
	}
	check := func(ctx context.Context, ep endpoint, key string, status int, body string) {
		t.Helper()
		w := request(ctx, ep.method, strings.Replace(ep.path, "ID", key, 1))
		if w.Code != status || w.Body.String() != body {
			t.Errorf("%s 响应 %d %s，期望 %d %s", ep.path, w.Code, w.Body, status, body)
		}
		if ctx.Err() == nil {
			t.Logf("%s %d 帖子查询 SQL: %s", ep.path, w.Code, lookup)
			if !strings.HasPrefix(lookup, "SELECT `id` FROM ") {
				t.Errorf("查存应仅读取 id，实际 SQL: %s", lookup)
			}
		}
	}
	expired, cancel := context.WithTimeout(t.Context(), 0)
	defer cancel()
	for _, ep := range endpoints {
		check(t.Context(), ep, pid, 200, ep.ok)
		check(t.Context(), ep, strconv.FormatInt(id+1, 10), 404, ep.missing)
		check(expired, ep, pid, 504, ep.timeout)
	}
	w := request(t.Context(), "GET", "/posts/"+pid)
	var result struct{ Info model.Post }
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 || result.Info.Content != post.Content {
		t.Fatalf("详情未完整返回大正文：status=%d err=%v", w.Code, err)
	}

	// 删除本次测试的临时帖子表，让 MySQL 返回真实的表不存在错误。
	if err := db.Migrator().DropTable(&model.Post{}); err != nil {
		t.Fatal(err)
	}
	for _, ep := range endpoints {
		check(t.Context(), ep, pid, 500, ep.dbError)
	}
}
