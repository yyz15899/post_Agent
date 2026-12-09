package llm

import (
	"context"
	"log"
	"os"

	"github.com/cloudwego/eino-ext/components/model/deepseek"
)

func NewChatModel(ctx context.Context) (*deepseek.ChatModel, error) {
	model, err := deepseek.NewChatModel(ctx, &deepseek.ChatModelConfig{
		APIKey: os.Getenv("DEEPSEEK_API_KEY"),
		Model:  os.Getenv("MODEL_LLM"),
	})
	if err != nil {
		log.Printf("模型生成失败:%v", err)
		return nil, err
	}
	return model, nil
}
