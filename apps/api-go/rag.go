package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"time"
)

type ragIndexResult struct {
	VideoID      string
	SubtitlePath string
	Hash         string
	Warning      string
}

type ragService struct {
	db        *database
	es        *elasticIndex
	embedder  *embeddingClient
	reranker  *rerankClient
	directory string
	logger    *log.Logger
}

func newRAGService(ctx context.Context, directory string, embedder *embeddingClient, reranker *rerankClient, logger *log.Logger) (*ragService, error) {
	databaseURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	elasticURL := strings.TrimSpace(os.Getenv("ELASTICSEARCH_URL"))
	if databaseURL == "" && elasticURL == "" {
		return nil, nil
	}
	if databaseURL == "" || elasticURL == "" {
		return nil, errors.New("DATABASE_URL 和 ELASTICSEARCH_URL 需要同时配置")
	}
	db, err := openDatabase(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	es, err := newElasticIndex(ctx, loadElasticConfig())
	if err != nil {
		db.Close()
		return nil, err
	}
	return &ragService{db: db, es: es, embedder: embedder, reranker: reranker, directory: directory, logger: logger}, nil
}

func (r *ragService) Close() {
	if r != nil && r.db != nil {
		r.db.Close()
	}
}

func (r *ragService) Enabled() bool {
	return r != nil && r.db != nil && r.es != nil
}

func (r *ragService) fingerprint(video VideoRecord, markdown string) string {
	model := ""
	if r.embedder != nil {
		model = r.embedder.Config.Model
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{
		video.ID, markdown, chunkerVersion, model, r.es.Config.Index, fmt.Sprint(r.es.Config.VectorDims),
	}, "|")))
	return hex.EncodeToString(sum[:])
}

type subtitleCacheInfo struct {
	Video    VideoRecord
	Markdown string
	Path     string
	Hash     string
}

// SaveSubtitle persists the canonical subtitle file and its metadata. It is
// called as soon as acquisition succeeds, so a later summary/index failure does
// not throw away an expensive transcript.
func (r *ragService) SaveSubtitle(ctx context.Context, task *StoredTask) (subtitleCacheInfo, error) {
	video := videoIdentityForTask(task)
	markdown := canonicalSubtitleMarkdown(task, video)
	subtitlePath, size, err := saveSubtitleFile(r.directory, video.ID, markdown)
	if err != nil {
		return subtitleCacheInfo{}, fmt.Errorf("保存字幕文件失败: %w", err)
	}
	hash := subtitleSHA256(markdown)
	if err := r.db.UpsertVideo(ctx, video); err != nil {
		return subtitleCacheInfo{}, fmt.Errorf("保存视频元数据失败: %w", err)
	}
	source := ""
	if task.TranscriptSource != nil {
		source = *task.TranscriptSource
	}
	language := ""
	if task.SubtitleLanguage != nil {
		language = *task.SubtitleLanguage
	}
	segments := make([]Segment, len(task.Segments))
	copy(segments, task.Segments)
	if err := r.db.SaveSubtitle(ctx, SubtitleRecord{
		VideoID: video.ID, TaskID: task.ID, SHA256: hash, Format: "markdown",
		Source: source, Language: language, Path: subtitlePath, SizeBytes: size, Segments: segments,
	}); err != nil {
		return subtitleCacheInfo{}, fmt.Errorf("保存字幕元数据失败: %w", err)
	}
	return subtitleCacheInfo{Video: video, Markdown: markdown, Path: subtitlePath, Hash: hash}, nil
}

// Index writes the canonical subtitle file, metadata and chunks to Postgres and
// the searchable chunk documents to Elasticsearch.
func (r *ragService) Index(ctx context.Context, task *StoredTask, chunks []Chunk) (ragIndexResult, error) {
	cached, err := r.SaveSubtitle(ctx, task)
	if err != nil {
		return ragIndexResult{}, err
	}
	video := cached.Video
	markdown := cached.Markdown

	texts := chunksText(chunks, segmentMap(task.Segments))
	vectors := [][]float32(nil)
	warning := ""
	if r.embedder != nil && r.embedder.Config.Enabled && len(texts) > 0 {
		embedCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
		vectors, err = r.embedder.Embed(embedCtx, texts)
		cancel()
		if err != nil {
			warning = "embedding 失败，已仅写入全文索引"
			r.logger.Printf("embedding 失败，索引降级为 BM25：%v", err)
			vectors = nil
		}
	}
	if err := r.es.IndexChunks(ctx, video, task.ID, chunks, texts, vectors); err != nil {
		return ragIndexResult{}, err
	}
	if err := r.db.ReplaceChunks(ctx, video.ID, task.ID, chunks, texts); err != nil {
		return ragIndexResult{}, fmt.Errorf("保存分块失败: %w", err)
	}
	return ragIndexResult{
		VideoID: video.ID, SubtitlePath: cached.Path, Hash: r.fingerprint(video, markdown), Warning: warning,
	}, nil
}

func (r *ragService) Search(ctx context.Context, task *StoredTask, query string, topK int) ([]RetrievalHit, error) {
	video := videoIdentityForTask(task)
	size := maxInt(topK*4, 30)
	bm25Hits, err := r.es.SearchBM25(ctx, query, video.ID, size)
	if err != nil {
		return nil, err
	}
	var knnHits []esHit
	if r.embedder != nil && r.embedder.Config.Enabled {
		embedCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		vectors, embedErr := r.embedder.Embed(embedCtx, []string{query})
		cancel()
		if embedErr != nil {
			r.logger.Printf("查询向量化失败，使用 BM25：%v", embedErr)
		} else if len(vectors) == 1 {
			knnHits, err = r.es.SearchKNN(ctx, vectors[0], video.ID, size)
			if err != nil {
				r.logger.Printf("kNN 检索失败，使用 BM25：%v", err)
				knnHits = nil
			}
		}
	}

	type candidate struct {
		Source esHit
		BM25   float64
		Vector float64
		RRF    float64
	}
	candidates := make(map[string]*candidate)
	for rank, hit := range bm25Hits {
		id := hit.Source.ChunkID
		if id == "" {
			continue
		}
		item := candidates[id]
		if item == nil {
			item = &candidate{Source: hit}
			candidates[id] = item
		}
		item.BM25 = hit.Score
		item.RRF += 1 / float64(retrievalRankConstant+rank+1)
	}
	for rank, hit := range knnHits {
		id := hit.Source.ChunkID
		if id == "" {
			continue
		}
		item := candidates[id]
		if item == nil {
			item = &candidate{Source: hit}
			candidates[id] = item
		}
		item.Vector = hit.Score
		item.RRF += 1 / float64(retrievalRankConstant+rank+1)
	}
	ordered := make([]*candidate, 0, len(candidates))
	for _, item := range candidates {
		ordered = append(ordered, item)
	}
	sort.SliceStable(ordered, func(left, right int) bool {
		return ordered[left].RRF > ordered[right].RRF
	})
	if len(ordered) > 20 {
		ordered = ordered[:20]
	}
	if r.reranker != nil && r.reranker.Config.Enabled && len(ordered) > 0 {
		documents := make([]string, 0, len(ordered))
		for _, item := range ordered {
			documents = append(documents, item.Source.Source.Text)
		}
		rerankCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		reranked, rerankErr := r.reranker.Rerank(rerankCtx, query, documents, topK)
		cancel()
		if rerankErr == nil {
			result := make([]RetrievalHit, 0, len(reranked))
			for _, hit := range reranked {
				item := ordered[hit.Index]
				result = append(result, retrievalHitFromES(item.Source, item.BM25, item.Vector, item.RRF, hit.Score))
			}
			return result, nil
		}
		r.logger.Printf("rerank 失败，使用 RRF 排序：%v", rerankErr)
	}
	if len(ordered) > topK {
		ordered = ordered[:topK]
	}
	result := make([]RetrievalHit, 0, len(ordered))
	for _, item := range ordered {
		result = append(result, retrievalHitFromES(item.Source, item.BM25, item.Vector, item.RRF, 0))
	}
	return result, nil
}

func retrievalHitFromES(hit esHit, bm25, vector, rrf, rerank float64) RetrievalHit {
	return RetrievalHit{
		ChunkID:    hit.Source.ChunkID,
		Text:       hit.Source.Text,
		Start:      hit.Source.Start,
		End:        hit.Source.End,
		SegmentIDs: hit.Source.SegmentIDs,
		BM25:       bm25,
		Vector:     vector,
		RRF:        rrf,
		Rerank:     rerank,
		ChunkIndex: -1,
	}
}

func (r *ragService) DeleteTask(ctx context.Context, taskID string) error {
	if !r.Enabled() {
		return nil
	}
	return r.es.DeleteTask(ctx, taskID)
}

func (r *ragService) Health(ctx context.Context) (bool, bool) {
	if !r.Enabled() {
		return false, false
	}
	dbOK := r.db.Ping(ctx) == nil
	esOK := r.es.Health(ctx) == nil
	return dbOK, esOK
}
