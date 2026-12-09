package middleware

import (
	"context"
	"errors"
	"log"
	"micro_user/gateway/dao"
	"micro_user/pb"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/juju/ratelimit"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

// 解析claims数据  拿到uid
func verify(tokenstr string, key []byte) (int64, error) {
	data := &jwt.RegisteredClaims{} // 接收解构后数据
	// 结构获取token
	token, err := jwt.ParseWithClaims(tokenstr, data, func(t *jwt.Token) (any, error) {
		return key, nil
	},
		jwt.WithValidMethods([]string{"HS256"}),
		jwt.WithExpirationRequired())
	if err != nil || !token.Valid {
		return 0, status.Error(codes.Unauthenticated, "token无效或已过期")
	}
	uid, err := strconv.ParseInt(data.Subject, 10, 64)
	if err != nil || uid <= 0 {
		return 0, status.Error(codes.Unauthenticated, "用户标识无效")
	}
	return uid, nil
}

// 鉴权中间件
func AuthInterceptor(client pb.UserServiceClient, key []byte) func(*gin.Context) {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		// 单独操作点赞接口(公用2s上下文时限)
		if c.Request.Method == http.MethodPost && c.FullPath() == "/api/posts/:id/vote" {
			c.Request = c.Request.WithContext(ctx) // 本次请求携带创建的2s上下文
		}
		authorization := c.GetHeader("Authorization") // 请求头中拿到
		parts := strings.Fields(authorization)        // 分割(按空格)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"msg": "缺少认证信息",
			})
			return
		}
		tokenstr := parts[1]                                           // 留下载荷(携带claims等信息)
		ctx = metadata.AppendToOutgoingContext(ctx, "token", tokenstr) // kv存入ctx
		uid, err := verify(tokenstr, key)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"msg": "鉴权失败",
			})
			return
		}
		userID := strconv.FormatInt(uid, 10)
		// 所有请求都先验 JWT，Redis 仅缓存已验证用户的资料。
		cacheKey := "micro_user:auth:profile:" + userID
		username, err := dao.RDB.Get(ctx, cacheKey).Result()
		var profile *pb.UserInfo
		switch {
		case err == nil:
			profile = &pb.UserInfo{UserId: userID, Username: username}

		case errors.Is(err, redis.Nil):
			profile, err = client.GetProfile(ctx, &emptypb.Empty{})
			if err != nil {
				httpCode := http.StatusInternalServerError
				message := "身份验证失败"

				switch status.Code(err) {
				case codes.Unauthenticated, codes.InvalidArgument:
					httpCode = http.StatusUnauthorized
					message = "登录已失效或用户不存在"
				case codes.DeadlineExceeded:
					httpCode = http.StatusGatewayTimeout
					message = "身份验证超时"
				case codes.Unavailable:
					httpCode = http.StatusServiceUnavailable
					message = "用户服务暂时不可用"
				}

				c.AbortWithStatusJSON(httpCode, gin.H{"msg": message})
				return
			}

			if cacheErr := dao.RDB.Set(ctx, cacheKey, profile.GetUsername(), 30*time.Second).Err(); cacheErr != nil {
				log.Printf("写入用户资料缓存失败: %v", cacheErr)
			}

		default:
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"msg": "鉴权缓存暂不可用"})
			return
		}
		c.Set("user_id", uid)
		c.Set("user_profile", profile)
		c.Next()
	}
}

// 令牌桶限流(配置补充速率和容量)
func NewBucket(fillInterval time.Duration, capacity int64) *ratelimit.Bucket {
	return ratelimit.NewBucket(fillInterval, capacity)
}

// var KeyLimitUser = "micro_user:agent:limit"

// 判断是否限流 每个用户对映接口并发安全
func Limit(fillInterval time.Duration, capacity int64) func(c *gin.Context) {
	var UserBucket = make(map[int64]*ratelimit.Bucket)
	var mutex sync.Mutex
	return func(c *gin.Context) {
		userid := c.GetInt64("user_id")
		// 拿出对应uid的剩余令牌

		mutex.Lock()
		bucket, ok := UserBucket[userid]
		if !ok {
			// 该用户第一次访问这个接口 创建一个令牌桶 同时将令牌减一
			bucket = NewBucket(fillInterval, capacity)
			UserBucket[userid] = bucket // 存入该uid的令牌桶
		}
		mutex.Unlock()
		// 用户重复该接口请求
		if bucket.TakeAvailable(1) == 0 { // 取出一个令牌 返回这次实际扣除的令牌数量
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
				"msg": "请求过快",
			})
			return
		}
		// 还有令牌 放行
		c.Next()
	}

}
