package httphandler

import (
	"context"
	"errors"
	"log"
	"micro_user/gateway/model"
	"micro_user/gateway/service"
	"net/http"
	"time"

	"github.com/cloudwego/eino-ext/components/model/deepseek"
	milvusRetriever "github.com/cloudwego/eino-ext/components/retriever/milvus2"
	"github.com/cloudwego/eino/schema"
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel"
)

type AgentHandler struct {
	retriever *milvusRetriever.Retriever
	model     *deepseek.ChatModel
}

func NewAgentHandler(retriever *milvusRetriever.Retriever, model *deepseek.ChatModel) *AgentHandler {
	return &AgentHandler{retriever: retriever, model: model}
}

func (p *AgentHandler) AgentChat(c *gin.Context) {
	var i = new(model.AgentChatRequest)
	if err := c.ShouldBindJSON(i); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"msg": "输入内容不合法"})
		return
	}
	//设置为30s上下文
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()

	req := &schema.Message{
		Role:    schema.User,
		Content: i.Message,
	}

	// 定义回调函数
	onChunk := func(content string) error {
		if err := ctx.Err(); err != nil { // 这里用 父ctx 错误时 只有可能是客户端断开连接
			return err
		}
		c.SSEvent("chunk", content)
		c.Writer.Flush()
		return nil
	}
	tracer := otel.Tracer("tool.GatewayName")
	AgentCtx, AgentSpan := tracer.Start(ctx, "agent_full")
	postsources, err := service.AgentChat(AgentCtx, req, p.model, p.retriever, onChunk)
	AgentSpan.End()
	if err != nil {
		log.Printf("AgentChat failed: %v", err)

		if c.Request.Context().Err() != nil {
			return // 请求已经取消，不再发送
		}
		if c.Writer.Written() { // 用于判断当前 HTTP 响应是否已经开始向客户端写入（或已经发送）,这里表示客户端开始响应
			// True表示继续执行
			c.SSEvent("error", "回答中断，请稍后重试") // 当内部发生异常中断时发送一条这样的错误提示
			c.Writer.Flush()                 // 强制将缓冲区的数据刷给客户端（确保前端能立刻收到这条错误消息，而不是卡在缓冲区）
			return
		}

		// 客户端还没有响应时
		switch {
		case errors.Is(err, service.ErrMessageEmpty):
			log.Printf("输入信息为空")
			c.JSON(http.StatusBadRequest, gin.H{"msg": "问题不能为空"})
			return
		case errors.Is(err, context.DeadlineExceeded): // 会检测%w封装的内层错误
			c.JSON(http.StatusGatewayTimeout, gin.H{"msg": "模型响应超时，请稍后重试"})
			return
		default:
			log.Printf("AgentChat failed,err:%v", err)
			c.JSON(http.StatusInternalServerError, gin.H{"msg": "服务暂时不可用"})
			return
		}
	}
	c.SSEvent("source", postsources)
	c.Writer.Flush()

}
