package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type elasticConfig struct {
	URL        string
	Index      string
	Username   string
	Password   string
	APIKey     string
	VectorDims int
	Enabled    bool
}

func loadElasticConfig() elasticConfig {
	base := strings.TrimSpace(os.Getenv("ELASTICSEARCH_URL"))
	index := strings.TrimSpace(os.Getenv("ELASTICSEARCH_INDEX"))
	if index == "" {
		index = "video_notes_chunks"
	}
	dims := envInt("ELASTICSEARCH_VECTOR_DIMS", 1024)
	if dims < 1 {
		dims = 1024
	}
	return elasticConfig{
		URL:        strings.TrimRight(base, "/"),
		Index:      index,
		Username:   strings.TrimSpace(os.Getenv("ELASTICSEARCH_USERNAME")),
		Password:   strings.TrimSpace(os.Getenv("ELASTICSEARCH_PASSWORD")),
		APIKey:     strings.TrimSpace(os.Getenv("ELASTICSEARCH_API_KEY")),
		VectorDims: dims,
		Enabled:    base != "",
	}
}

type elasticIndex struct {
	Config elasticConfig
	Client *http.Client
}

type esSource struct {
	ChunkID        string   `json:"chunk_id"`
	VideoID        string   `json:"video_id"`
	TaskID         string   `json:"task_id"`
	Title          string   `json:"title"`
	Text           string   `json:"text"`
	Start          *float64 `json:"start"`
	End            *float64 `json:"end"`
	SegmentIDs     []string `json:"segment_ids"`
	Ordinal        int      `json:"ordinal"`
	ChunkerVersion string   `json:"chunker_version"`
}

type esHit struct {
	Source esSource
	Score  float64
}

func newElasticIndex(ctx context.Context, config elasticConfig) (*elasticIndex, error) {
	index := &elasticIndex{Config: config, Client: &http.Client{Timeout: 30 * time.Second}}
	if err := index.ping(ctx); err != nil {
		return nil, err
	}
	if err := index.ensureMapping(ctx); err != nil {
		return nil, err
	}
	return index, nil
}

func (e *elasticIndex) ping(ctx context.Context) error {
	status, body, err := e.request(ctx, http.MethodGet, "/_cluster/health?wait_for_status=yellow&timeout=10s", nil, "")
	if err != nil {
		return fmt.Errorf("Elasticsearch 不可用: %w", err)
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("Elasticsearch 健康检查失败 HTTP %d", status)
	}
	var decoded struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil || decoded.Status == "" {
		return fmt.Errorf("Elasticsearch 返回了无效的健康响应")
	}
	return nil
}

func (e *elasticIndex) ensureMapping(ctx context.Context) error {
	status, _, err := e.request(ctx, http.MethodHead, "/"+e.Config.Index, nil, "")
	if err != nil {
		return err
	}
	if status == http.StatusOK {
		return nil
	}
	mapping := fmt.Sprintf(`{
		"settings": {
			"number_of_shards": 1,
			"number_of_replicas": 0,
			"analysis": {
				"tokenizer": {
					"cjk_bigram": {
						"type": "ngram",
						"min_gram": 1,
						"max_gram": 2,
						"token_chars": ["letter", "digit"]
					}
				},
				"analyzer": {
					"cjk_analyzer": {
						"type": "custom",
						"tokenizer": "cjk_bigram",
						"filter": ["lowercase"]
					}
				}
			}
		},
		"mappings": {
			"properties": {
				"chunk_id": {"type": "keyword"},
				"video_id": {"type": "keyword"},
				"task_id": {"type": "keyword"},
				"title": {"type": "text", "analyzer": "cjk_analyzer", "fields": {"standard": {"type": "text", "analyzer": "standard"}}},
				"text": {"type": "text", "analyzer": "cjk_analyzer", "fields": {"standard": {"type": "text", "analyzer": "standard"}}},
				"start": {"type": "double"},
				"end": {"type": "double"},
				"segment_ids": {"type": "keyword"},
				"ordinal": {"type": "integer"},
				"chunker_version": {"type": "keyword"},
				"embedding": {"type": "dense_vector", "dims": %d, "index": true, "similarity": "cosine"}
			}
		}
	}`, e.Config.VectorDims)
	status, body, err := e.request(ctx, http.MethodPut, "/"+e.Config.Index, []byte(mapping), "application/json")
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("创建 Elasticsearch 索引失败 HTTP %d: %s", status, strings.TrimSpace(string(body)))
	}
	return nil
}

func (e *elasticIndex) request(ctx context.Context, method, path string, body []byte, contentType string) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, e.Config.URL+path, reader)
	if err != nil {
		return 0, nil, err
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if e.Config.APIKey != "" {
		request.Header.Set("Authorization", "ApiKey "+e.Config.APIKey)
	} else if e.Config.Username != "" {
		request.SetBasicAuth(e.Config.Username, e.Config.Password)
	}
	response, err := e.Client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 16*1024*1024))
	if err != nil {
		return response.StatusCode, nil, err
	}
	return response.StatusCode, data, nil
}

func (e *elasticIndex) deleteVideo(ctx context.Context, videoID string) error {
	query := fmt.Sprintf(`{"query":{"term":{"video_id":%q}}}`, videoID)
	status, body, err := e.request(ctx, http.MethodPost, "/"+e.Config.Index+"/_delete_by_query?refresh=true&conflicts=proceed", []byte(query), "application/json")
	if err != nil {
		return err
	}
	if status == http.StatusNotFound {
		return nil
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("删除旧索引失败 HTTP %d: %s", status, strings.TrimSpace(string(body)))
	}
	return nil
}

func (e *elasticIndex) IndexChunks(ctx context.Context, video VideoRecord, taskID string, chunks []Chunk, texts []string, vectors [][]float32) error {
	if err := e.ensureMapping(ctx); err != nil {
		return err
	}
	if err := e.deleteVideo(ctx, video.ID); err != nil {
		return err
	}
	if len(chunks) == 0 {
		return nil
	}
	var bulk bytes.Buffer
	encoder := json.NewEncoder(&bulk)
	for index, chunk := range chunks {
		if err := encoder.Encode(map[string]any{"index": map[string]any{"_index": e.Config.Index, "_id": video.ID + ":" + chunk.ID}}); err != nil {
			return err
		}
		document := map[string]any{
			"chunk_id":        chunk.ID,
			"video_id":        video.ID,
			"task_id":         taskID,
			"title":           video.Title,
			"text":            texts[index],
			"start":           chunk.Start,
			"end":             chunk.End,
			"segment_ids":     chunk.SegmentIDs,
			"ordinal":         chunk.Ordinal,
			"chunker_version": chunkerVersion,
		}
		if index < len(vectors) && len(vectors[index]) > 0 {
			document["embedding"] = vectors[index]
		}
		if err := encoder.Encode(document); err != nil {
			return err
		}
	}
	status, body, err := e.request(ctx, http.MethodPost, "/_bulk?refresh=true", bulk.Bytes(), "application/x-ndjson")
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("Elasticsearch 批量写入失败 HTTP %d: %s", status, strings.TrimSpace(string(body)))
	}
	var decoded struct {
		Errors bool `json:"errors"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return fmt.Errorf("Elasticsearch 返回了无效的批量响应")
	}
	if decoded.Errors {
		return fmt.Errorf("Elasticsearch 批量写入存在失败项")
	}
	return nil
}

func (e *elasticIndex) searchRequest(ctx context.Context, body any) ([]esHit, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	status, data, err := e.request(ctx, http.MethodPost, "/"+e.Config.Index+"/_search", encoded, "application/json")
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("Elasticsearch 检索失败 HTTP %d: %s", status, strings.TrimSpace(string(data)))
	}
	var decoded struct {
		Hits struct {
			Hits []struct {
				Score  float64  `json:"_score"`
				Source esSource `json:"_source"`
			} `json:"hits"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil, err
	}
	hits := make([]esHit, 0, len(decoded.Hits.Hits))
	for _, item := range decoded.Hits.Hits {
		hits = append(hits, esHit{Source: item.Source, Score: item.Score})
	}
	return hits, nil
}

func (e *elasticIndex) SearchBM25(ctx context.Context, query, videoID string, size int) ([]esHit, error) {
	filter := make([]any, 0, 1)
	if videoID != "" {
		filter = append(filter, map[string]any{"term": map[string]any{"video_id": videoID}})
	}
	boolQuery := map[string]any{
		"must": []any{map[string]any{"multi_match": map[string]any{
			"query":  query,
			"fields": []string{"text^3", "text.standard^2", "title"},
			"type":   "best_fields",
		}}},
	}
	if len(filter) > 0 {
		boolQuery["filter"] = filter
	}
	return e.searchRequest(ctx, map[string]any{
		"size":    size,
		"query":   map[string]any{"bool": boolQuery},
		"_source": true,
	})
}

func (e *elasticIndex) SearchKNN(ctx context.Context, vector []float32, videoID string, size int) ([]esHit, error) {
	knn := map[string]any{
		"field":          "embedding",
		"query_vector":   vector,
		"k":              size,
		"num_candidates": maxInt(size*4, 100),
	}
	if videoID != "" {
		knn["filter"] = map[string]any{"term": map[string]any{"video_id": videoID}}
	}
	return e.searchRequest(ctx, map[string]any{
		"size":    size,
		"knn":     knn,
		"_source": true,
	})
}

func maxInt(left, right int) int {
	if left > right {
		return left
	}
	return right
}

func (e *elasticIndex) DeleteTask(ctx context.Context, taskID string) error {
	query := fmt.Sprintf(`{"query":{"term":{"task_id":%q}}}`, taskID)
	status, _, err := e.request(ctx, http.MethodPost, "/"+e.Config.Index+"/_delete_by_query?refresh=true&conflicts=proceed", []byte(query), "application/json")
	if err != nil {
		return err
	}
	if status == http.StatusNotFound {
		return nil
	}
	return nil
}

func (e *elasticIndex) Health(ctx context.Context) error {
	return e.ping(ctx)
}
