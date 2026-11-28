package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBuildChunksKeepsCoverageAndOverlap(t *testing.T) {
	segments := make([]Segment, 0, 40)
	for index := 0; index < 40; index++ {
		start := float64(index * 3)
		end := start + 2
		segments = append(segments, Segment{ID: fmt.Sprintf("s%d", index+1), Start: ptr(start), End: ptr(end), Text: strings.Repeat("测试内容", 5)})
	}
	options := chunkOptions{TargetTokens: 100, MaxTokens: 150, OverlapTokens: 20, MinSegments: 2}
	chunks := buildChunks(segments, options)
	if len(chunks) < 5 {
		t.Fatalf("分块过少: %d", len(chunks))
	}
	covered := make(map[string]bool)
	for _, chunk := range chunks {
		if chunk.Tokens > options.MaxTokens+estimateTokens(segments[0].Text) {
			t.Fatalf("分块超出上限: %d tokens", chunk.Tokens)
		}
		for _, id := range chunk.SegmentIDs {
			covered[id] = true
		}
	}
	if len(covered) != len(segments) {
		t.Fatalf("分块没有覆盖全部字幕: %d/%d", len(covered), len(segments))
	}
	for index := 1; index < len(chunks); index++ {
		previous := make(map[string]bool)
		for _, id := range chunks[index-1].SegmentIDs {
			previous[id] = true
		}
		overlap := false
		for _, id := range chunks[index].SegmentIDs {
			if previous[id] {
				overlap = true
			}
		}
		if !overlap {
			t.Fatalf("相邻分块没有重叠: %d/%d", index-1, index)
		}
	}
	if chunks[0].Start == nil || *chunks[0].Start != 0 {
		t.Fatalf("首块开始时间 = %v", chunks[0].Start)
	}
}

func TestTokenizeAndBM25RankChinese(t *testing.T) {
	texts := []string{"期货对冲可以锁定价格", "手机端分享链接最方便", "字幕时间戳用于回到原片核对"}
	index := newBM25(textTokens(texts))
	hits := index.Search(tokenize("时间戳"), 3)
	if len(hits) == 0 || hits[0].Chunk != 2 {
		t.Fatalf("时间戳没有命中第三块: %+v", hits)
	}
	hits = index.Search(tokenize("对冲 价格"), 3)
	if len(hits) == 0 || hits[0].Chunk != 0 {
		t.Fatalf("对冲价格没有命中第一块: %+v", hits)
	}
}

func TestEmbeddingClientBatchesAndNormalizes(t *testing.T) {
	var batches atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-test" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		var body struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("请求无效: %v", err)
		}
		if len(body.Input) > 2 {
			t.Errorf("批次超过 2: %d", len(body.Input))
		}
		batches.Add(1)
		data := make([]map[string]any, 0, len(body.Input))
		for index := range body.Input {
			data = append(data, map[string]any{"index": index, "embedding": []float64{3, 4}})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer server.Close()
	client := &embeddingClient{
		Config: embeddingConfig{BaseURL: server.URL, APIKey: "sk-test", Model: "text-embedding-v4", Batch: 2, Enabled: true},
		Client: server.Client(),
	}
	vectors, err := client.Embed(context.Background(), []string{"a", "b", "c"})
	if err != nil {
		t.Fatal(err)
	}
	if len(vectors) != 3 || batches.Load() != 2 {
		t.Fatalf("向量数 %d，批次数 %d", len(vectors), batches.Load())
	}
	if len(vectors[0]) != 2 || vectors[0][0] < 0.59 || vectors[0][0] > 0.61 {
		t.Fatalf("向量没有归一化: %v", vectors[0])
	}
}

func TestRerankClientDashScopeShape(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
			Input struct {
				Query     string   `json:"query"`
				Documents []string `json:"documents"`
			} `json:"input"`
			Parameters struct {
				TopN int `json:"top_n"`
			} `json:"parameters"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("请求无效: %v", err)
		}
		if body.Model != "qwen3-rerank" || body.Input.Query != "时间戳" || len(body.Input.Documents) != 3 || body.Parameters.TopN != 2 {
			t.Errorf("rerank 请求不正确: %+v", body)
		}
		io.WriteString(w, `{"output":{"results":[{"index":2,"relevance_score":0.9},{"index":0,"relevance_score":0.5},{"index":1,"relevance_score":0.1}]}}`)
	}))
	defer server.Close()
	client := &rerankClient{
		Config: rerankConfig{BaseURL: server.URL, APIKey: "sk-test", Model: "qwen3-rerank", Style: "dashscope", Enabled: true},
		Client: server.Client(),
	}
	hits, err := client.Rerank(context.Background(), "时间戳", []string{"a", "b", "c"}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || hits[0].Index != 2 || hits[1].Index != 0 {
		t.Fatalf("rerank 排序不正确: %+v", hits)
	}
}

func TestQuoteVerification(t *testing.T) {
	segments := []Segment{
		{ID: "s1", Text: "字幕时间戳用于回到原片核对。"},
		{ID: "s2", Text: "没有时间戳时不能编造时间。"},
	}
	if !verifyQuote("字幕时间戳，用于回到原片核对", segments) {
		t.Fatal("忽略标点/空白的真实引用应通过")
	}
	if verifyQuote("模型自己编造的一句话", segments) {
		t.Fatal("不存在的引用不应通过")
	}
	if verifyQuote("时间戳", segments) {
		t.Fatal("过短的引用不应通过")
	}
	citations := buildCitations("字幕时间戳，用于回到原片核对", segments[:1])
	if len(citations) != 1 || !citations[0].Verified {
		t.Fatalf("引用未标记为已核对: %+v", citations)
	}
	if confidenceFor(0.9, citations) <= 0 {
		t.Fatal("置信度应大于 0")
	}
}

func TestRetrievedAnswerFlagsInventedQuote(t *testing.T) {
	var quote atomic.Value
	quote.Store("字幕时间戳用于回到原片核对")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		content, _ := json.Marshal(map[string]any{
			"text": "时间戳用于核对。", "evidenceIds": []string{"s1"}, "quote": quote.Load().(string),
		})
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": string(content)}}}})
	}))
	defer server.Close()
	disableAI(t)
	t.Setenv("LLM_API_KEY", "test-not-a-real-key")
	t.Setenv("LLM_MODEL", "test-model")
	t.Setenv("LLM_BASE_URL", server.URL+"/v1")
	segment := Segment{ID: "s1", Text: "字幕时间戳用于回到原片核对。"}
	answer, err := (&Intelligence{}).AnswerRetrieved("时间戳有什么用", []Segment{segment}, []Segment{segment}, false, 0.9)
	if err != nil {
		t.Fatal(err)
	}
	if answer.Mode != "ai" || len(answer.Citations) != 1 || !answer.Citations[0].Verified {
		t.Fatalf("真实引用没有被核对: %+v", answer)
	}
	quote.Store("模型自己编造的一句话")
	answer, err = (&Intelligence{}).AnswerRetrieved("时间戳有什么用", []Segment{segment}, []Segment{segment}, false, 0.9)
	if err != nil {
		t.Fatal(err)
	}
	if len(answer.Citations) != 1 || answer.Citations[0].Verified {
		t.Fatalf("编造的引用不应通过: %+v", answer.Citations)
	}
	if answer.Confidence >= 0.8 {
		t.Fatalf("未核对的引用不应有高置信度: %v", answer.Confidence)
	}
}

func TestAnswerWithoutEvidenceIsInsufficient(t *testing.T) {
	disableAI(t)
	t.Setenv("LLM_API_KEY", "test-not-a-real-key")
	t.Setenv("LLM_MODEL", "test-model")
	answer, err := (&Intelligence{}).AnswerRetrieved("没有依据的问题", nil, nil, false, 0.9)
	if err != nil {
		t.Fatal(err)
	}
	if answer.Mode != "insufficient" || len(answer.Evidence) != 0 {
		t.Fatalf("无证据时应拒答: %+v", answer)
	}
}

func TestSearchEndpointUsesBM25AndDegrades(t *testing.T) {
	disableAI(t)
	t.Setenv("EMBEDDING_API_KEY", "")
	t.Setenv("RERANK_API_KEY", "")
	t.Setenv("DATA_DIR", t.TempDir())
	app, err := NewApp(fakeMedia(&atomic.Bool{}))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(app.Handler())
	defer server.Close()
	defer app.Close()
	client := testClient{t: t, base: server.URL}
	status, data := client.post("/tasks", map[string]any{"source": "manual", "transcript": "[00:00] 期货对冲可以锁定价格。\n[00:10] 手机端最方便的入口是系统分享。\n[00:20] 字幕时间戳用于回到原片核对。"})
	if status != http.StatusCreated {
		t.Fatalf("创建任务失败: %d %s", status, data)
	}
	var created map[string]any
	if err := json.Unmarshal(data, &created); err != nil {
		t.Fatal(err)
	}
	client.completed(created["id"].(string))
	status, data = client.post("/tasks/"+created["id"].(string)+"/search", map[string]any{"query": "时间戳", "topK": 3})
	if status != http.StatusOK {
		t.Fatalf("检索失败: %d %s", status, data)
	}
	var hits []map[string]any
	if err := json.Unmarshal(data, &hits); err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || !strings.Contains(hits[0]["text"].(string), "时间戳") {
		t.Fatalf("BM25 没有命中: %+v", hits)
	}
	status, data = client.get("/health")
	if status != http.StatusOK {
		t.Fatalf("健康检查失败: %d", status)
	}
	var health map[string]any
	if err := json.Unmarshal(data, &health); err != nil {
		t.Fatal(err)
	}
	retrieval := health["retrieval"].(map[string]any)
	if retrieval["embeddingConfigured"] != false || retrieval["rerankConfigured"] != false {
		t.Fatalf("未配置时不应声称启用: %+v", retrieval)
	}
}

func TestSearchUsesQwenEmbeddingAndRerank(t *testing.T) {
	disableAI(t)
	var embeddingCalls atomic.Int32
	var rerankCalls atomic.Int32
	embeddingServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		embeddingCalls.Add(1)
		var body struct {
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("embedding 请求无效: %v", err)
		}
		data := make([]map[string]any, 0, len(body.Input))
		for index, text := range body.Input {
			vector := []float64{0, 1, 0, 0}
			if strings.Contains(text, "时间戳") {
				vector = []float64{1, 0, 0, 0}
			}
			data = append(data, map[string]any{"index": index, "embedding": vector})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer embeddingServer.Close()
	rerankServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rerankCalls.Add(1)
		var body struct {
			Input struct {
				Documents []string `json:"documents"`
			} `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("rerank 请求无效: %v", err)
		}
		results := make([]map[string]any, 0, len(body.Input.Documents))
		for index, document := range body.Input.Documents {
			score := 0.3
			if strings.Contains(document, "时间戳") {
				score = 0.95
			}
			results = append(results, map[string]any{"index": index, "relevance_score": score})
		}
		json.NewEncoder(w).Encode(map[string]any{"output": map[string]any{"results": results}})
	}))
	defer rerankServer.Close()

	t.Setenv("EMBEDDING_BASE_URL", embeddingServer.URL)
	t.Setenv("EMBEDDING_API_KEY", "sk-test")
	t.Setenv("EMBEDDING_MODEL", "text-embedding-v4")
	t.Setenv("RERANK_BASE_URL", rerankServer.URL)
	t.Setenv("RERANK_API_KEY", "sk-test")
	t.Setenv("RERANK_MODEL", "qwen3-rerank")
	t.Setenv("DATA_DIR", t.TempDir())
	app, err := NewApp(fakeMedia(&atomic.Bool{}))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(app.Handler())
	defer server.Close()
	defer app.Close()
	client := testClient{t: t, base: server.URL}
	status, data := client.post("/tasks", map[string]any{"source": "manual", "transcript": "[00:00] 期货对冲可以锁定价格。\n[00:10] 手机端最方便的入口是系统分享。\n[00:20] 字幕时间戳用于回到原片核对。"})
	if status != http.StatusCreated {
		t.Fatalf("创建任务失败: %d %s", status, data)
	}
	var created map[string]any
	if err := json.Unmarshal(data, &created); err != nil {
		t.Fatal(err)
	}
	client.completed(created["id"].(string))
	status, data = client.post("/tasks/"+created["id"].(string)+"/search", map[string]any{"query": "时间戳", "topK": 2})
	if status != http.StatusOK {
		t.Fatalf("检索失败: %d %s", status, data)
	}
	var hits []map[string]any
	if err := json.Unmarshal(data, &hits); err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || !strings.Contains(hits[0]["text"].(string), "时间戳") {
		t.Fatalf("混合检索没有命中: %+v", hits)
	}
	if hits[0]["rerank"].(float64) <= 0.9 {
		t.Fatalf("rerank 分数没有生效: %+v", hits[0])
	}
	if embeddingCalls.Load() == 0 || rerankCalls.Load() == 0 {
		t.Fatalf("embedding/rerank 未被调用: %d/%d", embeddingCalls.Load(), rerankCalls.Load())
	}
}
