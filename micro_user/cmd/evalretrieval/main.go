package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"micro_user/gateway/rag"
	"os"
	"strconv"
	"strings"

	"github.com/cloudwego/eino-ext/components/embedding/ark"
	"github.com/cloudwego/eino-ext/components/retriever/milvus2"
	"github.com/cloudwego/eino-ext/components/retriever/milvus2/search_mode"
	"github.com/joho/godotenv"
	"github.com/milvus-io/milvus/client/v2/milvusclient"
)

// 测试集数据表
type evalCase struct {
	Question string `json:"question"`
	Expected int64  `json:"expected"`
}

// 聚合
type caseResult struct {
	evalresult evalCase // 对应 "题目"
	returned   []string // 每个问题返回的pid
}

// 构建TopK可变的Retriever
func NewRetriever(ctx context.Context, collection string, TopK int64, embedding *ark.Embedder, client *milvusclient.Client) (*milvus2.Retriever, error) {
	retriever, err := milvus2.NewRetriever(ctx, &milvus2.RetrieverConfig{
		Client:      client,
		Embedding:   embedding,
		Collection:  collection,
		VectorField: "vector",
		TopK:        int(TopK),
		SearchMode:  search_mode.NewApproximate(milvus2.COSINE),
	})
	if err != nil {
		log.Printf("初始化Retriever失败")
		return nil, err
	}
	return retriever, nil
}

// 获取文件内容并序列化
func LoadCase(file string) ([]evalCase, error) {
	// 获取文件内容
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// 停止读取
	var cases []evalCase
	sc := bufio.NewScanner(f) // 逐行读取文件 可以通过.Text拿到每行文本
	for i := 1; sc.Scan(); i++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" { // 允许末尾空行
			continue
		}
		var ec evalCase
		if err := json.Unmarshal([]byte(line), &ec); err != nil {
			return nil, fmt.Errorf("第 %d 行: %w", i, err)
		}
		cases = append(cases, ec)
	}
	return cases, sc.Err()
}
func main() {
	if err := godotenv.Load(".env"); err != nil {
		log.Printf("读取 .env 失败，将使用进程环境变量：%v", err)
	}
	// 评测集
	ctx := context.Background()
	MilClient, err := rag.NewMilvusClient(ctx)
	if err != nil {
		log.Printf("client初始化失败")
		return
	}
	Embedding, err := rag.NewEmbedder(ctx)
	if err != nil {
		log.Printf("Embedding初始化失败")
		return
	}
	//
	// Indexer, err := rag.NewIndexer(ctx, "post_docs", Embedding)
	// if err != nil {
	// 	log.Printf("初始化Indexer失败")
	// 	return
	// }
	topk := flag.Int("topk", 2, "每次检索返回条数")
	threshold := flag.Float64("threshold", 0.4, "相似度阈值")
	flag.Parse()
	Retriever, err := NewRetriever(ctx, "post_docs", int64(*topk), Embedding, MilClient)
	if err != nil {
		log.Printf("Retriever初始化失败")
		return
	}

	//
	// err = dao.InitDB()
	// if err != nil {
	// 	log.Printf("DB初始化失败")
	// 	return
	// }

	// 同步milvus 专用
	// get failed_post
	// Posts, err := dao.ListPost(ctx, 1000)
	// if err != nil {
	// 	log.Printf("同步post到milvus失败")
	// 	return
	// }
	// // sync milvus
	// docs := rag.PostToDocument(Posts)
	// _, err = Indexer.Store(ctx, docs)
	// if err != nil {
	// 	log.Printf("同步post到milvus失败")
	// 	return
	// }
	//

	// DAO相关

	// 获取文件json信息
	cases, err := LoadCase("bench/eval_questions.jsonl")
	if err != nil {
		log.Printf("获取测试数据OR序列化失败")
		return
	}
	//
	results := make([]caseResult, 0, len(cases))

	// 获取相关问题 并从milvus获取回答Docs
	for _, question := range cases {
		// 每一题先存入题目
		cr := caseResult{evalresult: question}
		docs, err := Retriever.Retrieve(ctx, question.Question)
		if err != nil {
			log.Printf("获取Post文档失败")
			return
		}
		expected := strconv.FormatInt(question.Expected, 10)
		for _, doc := range docs {
			pid := fmt.Sprint(doc.MetaData["post_id"])
			score := doc.Score()

			if score < *threshold {
				if question.Expected > 0 && pid == expected {
					log.Printf("预期帖被阈值过滤 题目=%q 帖子ID=%s 分数=%.6f",
						question.Question, pid, score)
				}
				continue
			}

			cr.returned = append(cr.returned, pid)
			if question.Expected == 0 {
				log.Printf("负例误召回 题目=%q 帖子ID=%s 分数=%.4f 正文=%q",
					question.Question, pid, score, doc.Content)
			}
		}
		// 存入 "评卷机"
		results = append(results, cr)
	}

	// 评卷
	hit1, hitK, falsePos, posNum, negNum := 0, 0, 0, 0, 0
	// 分别衡量 排序质量(第一名就是最准确的?)  召回质量(答案在这K个数里吗)
	for _, r := range results {
		expected := strconv.FormatInt(r.evalresult.Expected, 10)
		if r.evalresult.Expected == 0 {
			negNum++
			if len(r.returned) > 0 {
				falsePos++
			}
			continue
		}
		posNum++
		if len(r.returned) > 0 && r.returned[0] == expected {
			hit1++
		}
		for _, pid := range r.returned {
			if pid == expected {
				hitK++
				break
			}

		}
	}
	fmt.Printf("hit@1: %d/%d\nhit@k: %d/%d\n负例误召回: %d/%d\n", hit1, posNum, hitK, posNum, falsePos, negNum)

}
