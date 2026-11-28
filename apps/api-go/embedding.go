package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

const (
	defaultEmbeddingBaseURL = "https://dashscope.aliyuncs.com/compatible-mode/v1"
	defaultEmbeddingModel   = "text-embedding-v4"
)

type embeddingConfig struct {
	BaseURL string
	APIKey  string
	Model   string
	Batch   int
	Enabled bool
}

func isPlaceholderKey(key string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(key))
	if trimmed == "" {
		return true
	}
	rest := strings.TrimPrefix(trimmed, "sk-")
	if rest != trimmed && rest != "" && strings.Trim(rest, "x") == "" {
		return true
	}
	return false
}

func loadEmbeddingConfig() embeddingConfig {
	key := strings.TrimSpace(os.Getenv("EMBEDDING_API_KEY"))
	base := strings.TrimSpace(os.Getenv("EMBEDDING_BASE_URL"))
	if base == "" {
		base = defaultEmbeddingBaseURL
	}
	model := strings.TrimSpace(os.Getenv("EMBEDDING_MODEL"))
	if model == "" {
		model = defaultEmbeddingModel
	}
	batch := envInt("EMBEDDING_BATCH_SIZE", 10)
	if batch < 1 {
		batch = 1
	}
	if batch > 64 {
		batch = 64
	}
	return embeddingConfig{
		BaseURL: strings.TrimRight(base, "/"),
		APIKey:  key,
		Model:   model,
		Batch:   batch,
		Enabled: !isPlaceholderKey(key),
	}
}

type embeddingClient struct {
	Config embeddingConfig
	Client *http.Client
}

func newEmbeddingClient(config embeddingConfig) *embeddingClient {
	return &embeddingClient{Config: config, Client: &http.Client{Timeout: 45 * time.Second}}
}

var errEmbeddingDisabled = errors.New("embedding 未配置")

func (c *embeddingClient) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if !c.Config.Enabled {
		return nil, errEmbeddingDisabled
	}
	if len(texts) == 0 {
		return nil, nil
	}
	vectors := make([][]float32, 0, len(texts))
	dimension := 0
	for start := 0; start < len(texts); start += c.Config.Batch {
		stop := start + c.Config.Batch
		if stop > len(texts) {
			stop = len(texts)
		}
		batch, err := c.embedBatch(ctx, texts[start:stop])
		if err != nil {
			return nil, err
		}
		for _, vector := range batch {
			if dimension == 0 {
				dimension = len(vector)
			} else if len(vector) != dimension {
				return nil, errors.New("embedding 返回的向量维度不一致")
			}
			vectors = append(vectors, vector)
		}
	}
	return vectors, nil
}

func (c *embeddingClient) embedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	body, err := json.Marshal(struct {
		Model          string   `json:"model"`
		Input          []string `json:"input"`
		EncodingFormat string   `json:"encoding_format"`
	}{Model: c.Config.Model, Input: texts, EncodingFormat: "float"})
	if err != nil {
		return nil, err
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Config.BaseURL+"/embeddings", bytes.NewReader(body))
		if err != nil {
			return nil, errors.New("embedding 服务地址无效")
		}
		request.Header.Set("Authorization", "Bearer "+c.Config.APIKey)
		request.Header.Set("Content-Type", "application/json")
		response, err := c.Client.Do(request)
		if err != nil {
			lastErr = errors.New("embedding 服务连接失败")
			sleepBeforeRetry(ctx, attempt)
			continue
		}
		payload, readErr := io.ReadAll(io.LimitReader(response.Body, 32*1024*1024))
		response.Body.Close()
		if readErr != nil {
			return nil, errors.New("embedding 响应读取失败")
		}
		if response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500 {
			lastErr = fmt.Errorf("embedding 服务返回 HTTP %d", response.StatusCode)
			sleepBeforeRetry(ctx, attempt)
			continue
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			var failure struct {
				Error struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			_ = json.Unmarshal(payload, &failure)
			message := strings.TrimSpace(failure.Error.Message)
			if message == "" {
				message = "请检查 EMBEDDING 服务地址、密钥和模型"
			}
			return nil, fmt.Errorf("embedding 服务返回 HTTP %d：%s", response.StatusCode, message)
		}
		var decoded struct {
			Data []struct {
				Embedding []float64 `json:"embedding"`
				Index     int       `json:"index"`
			} `json:"data"`
		}
		if err := json.Unmarshal(payload, &decoded); err != nil {
			return nil, errors.New("embedding 服务返回的不是有效 JSON")
		}
		if len(decoded.Data) != len(texts) {
			return nil, errors.New("embedding 服务返回的向量数量不正确")
		}
		sort.Slice(decoded.Data, func(left, right int) bool {
			return decoded.Data[left].Index < decoded.Data[right].Index
		})
		vectors := make([][]float32, 0, len(decoded.Data))
		for _, item := range decoded.Data {
			if len(item.Embedding) == 0 {
				return nil, errors.New("embedding 服务返回了空向量")
			}
			vectors = append(vectors, normalizeVector(item.Embedding))
		}
		return vectors, nil
	}
	return nil, lastErr
}

func sleepBeforeRetry(ctx context.Context, attempt int) {
	delay := time.Duration(400*(attempt+1)) * time.Millisecond
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

func normalizeVector(values []float64) []float32 {
	sum := 0.0
	for _, value := range values {
		sum += value * value
	}
	norm := math.Sqrt(sum)
	vector := make([]float32, len(values))
	if norm == 0 {
		return vector
	}
	for index, value := range values {
		vector[index] = float32(value / norm)
	}
	return vector
}

func cosineSimilarity(left, right []float32) float64 {
	if len(left) != len(right) || len(left) == 0 {
		return 0
	}
	score := 0.0
	for index := range left {
		score += float64(left[index] * right[index])
	}
	return score
}
