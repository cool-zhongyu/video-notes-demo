package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

const (
	defaultRerankBaseURL = "https://dashscope.aliyuncs.com/api/v1/services/rerank/text-rerank/text-rerank"
	defaultRerankModel   = "qwen3-rerank"
)

type rerankConfig struct {
	BaseURL string
	APIKey  string
	Model   string
	Style   string
	TopN    int
	Enabled bool
}

func loadRerankConfig() rerankConfig {
	key := strings.TrimSpace(os.Getenv("RERANK_API_KEY"))
	base := strings.TrimSpace(os.Getenv("RERANK_BASE_URL"))
	if base == "" {
		base = defaultRerankBaseURL
	}
	model := strings.TrimSpace(os.Getenv("RERANK_MODEL"))
	if model == "" {
		model = defaultRerankModel
	}
	style := strings.ToLower(strings.TrimSpace(os.Getenv("RERANK_API_STYLE")))
	if style != "standard" {
		style = "dashscope"
	}
	topN := envInt("RERANK_TOP_N", 5)
	if topN < 1 {
		topN = 5
	}
	return rerankConfig{
		BaseURL: strings.TrimRight(base, "/"),
		APIKey:  key,
		Model:   model,
		Style:   style,
		TopN:    topN,
		Enabled: !isPlaceholderKey(key),
	}
}

type rerankHit struct {
	Index int
	Score float64
}

type rerankClient struct {
	Config rerankConfig
	Client *http.Client
}

func newRerankClient(config rerankConfig) *rerankClient {
	return &rerankClient{Config: config, Client: &http.Client{Timeout: 25 * time.Second}}
}

func (c *rerankClient) Rerank(ctx context.Context, query string, documents []string, topN int) ([]rerankHit, error) {
	if !c.Config.Enabled {
		return nil, errors.New("rerank 未配置")
	}
	if len(documents) == 0 {
		return nil, nil
	}
	if topN <= 0 || topN > len(documents) {
		topN = len(documents)
	}
	var body []byte
	var err error
	if c.Config.Style == "standard" {
		body, err = json.Marshal(struct {
			Model     string   `json:"model"`
			Query     string   `json:"query"`
			Documents []string `json:"documents"`
			TopN      int      `json:"top_n"`
		}{Model: c.Config.Model, Query: query, Documents: documents, TopN: topN})
	} else {
		body, err = json.Marshal(struct {
			Model string `json:"model"`
			Input struct {
				Query     string   `json:"query"`
				Documents []string `json:"documents"`
			} `json:"input"`
			Parameters struct {
				TopN            int  `json:"top_n"`
				ReturnDocuments bool `json:"return_documents"`
			} `json:"parameters"`
		}{
			Model: c.Config.Model,
			Input: struct {
				Query     string   `json:"query"`
				Documents []string `json:"documents"`
			}{Query: query, Documents: documents},
			Parameters: struct {
				TopN            int  `json:"top_n"`
				ReturnDocuments bool `json:"return_documents"`
			}{TopN: topN, ReturnDocuments: false},
		})
	}
	if err != nil {
		return nil, err
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Config.BaseURL, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("rerank 服务地址无效")
	}
	request.Header.Set("Authorization", "Bearer "+c.Config.APIKey)
	request.Header.Set("Content-Type", "application/json")
	response, err := c.Client.Do(request)
	if err != nil {
		return nil, errors.New("rerank 服务连接失败")
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, 8*1024*1024))
	if err != nil {
		return nil, errors.New("rerank 响应读取失败")
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("rerank 服务返回 HTTP %d", response.StatusCode)
	}
	var decoded struct {
		Output struct {
			Results []struct {
				Index int     `json:"index"`
				Score float64 `json:"relevance_score"`
			} `json:"results"`
		} `json:"output"`
		Results []struct {
			Index int     `json:"index"`
			Score float64 `json:"relevance_score"`
		} `json:"results"`
	}
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return nil, errors.New("rerank 服务返回的不是有效 JSON")
	}
	results := decoded.Output.Results
	if len(results) == 0 {
		results = decoded.Results
	}
	if len(results) == 0 {
		return nil, errors.New("rerank 服务没有返回结果")
	}
	hits := make([]rerankHit, 0, len(results))
	for _, result := range results {
		if result.Index < 0 || result.Index >= len(documents) {
			continue
		}
		hits = append(hits, rerankHit{Index: result.Index, Score: result.Score})
	}
	sort.SliceStable(hits, func(left, right int) bool {
		return hits[left].Score > hits[right].Score
	})
	if len(hits) > topN {
		hits = hits[:topN]
	}
	return hits, nil
}
