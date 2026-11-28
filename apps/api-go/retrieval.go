package main

import (
	"context"
	"encoding/gob"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	retrievalRankConstant  = 60
	retrievalContextTokens = 2200
)

type taskIndex struct {
	Version  string
	Model    string
	Dim      int
	Chunks   []Chunk
	Texts    []string
	Vectors  [][]float32
	BM25     *bm25Index
	Segments []Segment
	ByID     map[string]Segment
	Order    map[string]int
}

type RetrievalHit struct {
	ChunkID    string   `json:"chunkId"`
	Text       string   `json:"text"`
	Start      *float64 `json:"start"`
	End        *float64 `json:"end"`
	SegmentIDs []string `json:"segmentIds"`
	BM25       float64  `json:"bm25,omitempty"`
	Vector     float64  `json:"vector,omitempty"`
	RRF        float64  `json:"rrf"`
	Rerank     float64  `json:"rerank,omitempty"`
	ChunkIndex int      `json:"-"`
}

type indexFile struct {
	Version string
	Model   string
	Dim     int
	Vectors [][]float32
}

func (s *TaskService) indexPath(taskID string) string {
	return filepath.Join(s.directory, "index", taskID+".gob")
}

func (s *TaskService) loadIndexFile(taskID string) (indexFile, bool) {
	var file indexFile
	handle, err := os.Open(s.indexPath(taskID))
	if err != nil {
		return file, false
	}
	defer handle.Close()
	if err := gob.NewDecoder(handle).Decode(&file); err != nil {
		return file, false
	}
	return file, true
}

func (s *TaskService) saveIndexFile(taskID string, index *taskIndex) {
	if len(index.Vectors) == 0 {
		return
	}
	if err := os.MkdirAll(filepath.Join(s.directory, "index"), 0o755); err != nil {
		s.logger.Printf("检索索引目录创建失败：%v", err)
		return
	}
	temporary := s.indexPath(taskID) + ".tmp"
	handle, err := os.Create(temporary)
	if err != nil {
		s.logger.Printf("检索索引写入失败：%v", err)
		return
	}
	encoder := gob.NewEncoder(handle)
	encodeErr := encoder.Encode(indexFile{Version: index.Version, Model: index.Model, Dim: index.Dim, Vectors: index.Vectors})
	closeErr := handle.Close()
	if encodeErr != nil || closeErr != nil {
		os.Remove(temporary)
		s.logger.Printf("检索索引写入失败：%v", encodeErr)
		return
	}
	if err := os.Rename(temporary, s.indexPath(taskID)); err != nil {
		os.Remove(temporary)
		s.logger.Printf("检索索引写入失败：%v", err)
	}
}

func (s *TaskService) invalidateIndex(taskID string) {
	s.indexMu.Lock()
	delete(s.indexes, taskID)
	s.indexMu.Unlock()
	_ = os.Remove(s.indexPath(taskID))
}

func (s *TaskService) persistChunks(taskID string, chunks []Chunk) {
	s.mu.Lock()
	task := s.records[taskID]
	if task != nil {
		task.Chunks = chunks
		task.ChunkerVersion = chunkerVersion
	}
	s.mu.Unlock()
	if err := s.save(); err != nil {
		s.logger.Printf("检索分块保存失败：%v", err)
	}
}

// ensureIndex builds (once) the per-task retrieval index. Embedding failures only
// degrade retrieval to BM25; they must never fail note generation or Q&A.
func (s *TaskService) ensureIndex(taskID string) (*taskIndex, error) {
	s.indexMu.Lock()
	defer s.indexMu.Unlock()

	s.mu.Lock()
	task := s.records[taskID]
	if task == nil {
		s.mu.Unlock()
		return nil, notFound("没有找到这个任务")
	}
	segments := make([]Segment, len(task.Segments))
	copy(segments, task.Segments)
	chunks := make([]Chunk, len(task.Chunks))
	copy(chunks, task.Chunks)
	savedVersion := task.ChunkerVersion
	s.mu.Unlock()

	if cached, ok := s.indexes[taskID]; ok && cached.Version == chunkerVersion && len(cached.Chunks) == len(chunks) && len(chunks) > 0 {
		return cached, nil
	}
	if len(chunks) == 0 || savedVersion != chunkerVersion {
		chunks = buildChunks(segments, loadChunkOptions())
		s.persistChunks(taskID, chunks)
	}
	byID := segmentMap(segments)
	texts := chunksText(chunks, byID)
	index := &taskIndex{
		Version:  chunkerVersion,
		Chunks:   chunks,
		Texts:    texts,
		Segments: segments,
		ByID:     byID,
		Order:    make(map[string]int, len(segments)),
	}
	for position, segment := range segments {
		index.Order[segment.ID] = position
	}
	index.BM25 = newBM25(textTokens(texts))

	if s.embedder.Config.Enabled {
		index.Model = s.embedder.Config.Model
		if file, ok := s.loadIndexFile(taskID); ok && file.Version == chunkerVersion &&
			file.Model == index.Model && len(file.Vectors) == len(chunks) {
			index.Vectors = file.Vectors
			index.Dim = file.Dim
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
			vectors, err := s.embedder.Embed(ctx, texts)
			cancel()
			if err != nil {
				s.logger.Printf("embedding 建立失败，已降级为 BM25：%v", err)
			} else {
				index.Vectors = vectors
				if len(vectors) > 0 {
					index.Dim = len(vectors[0])
				}
				s.saveIndexFile(taskID, index)
			}
		}
	}
	s.indexes[taskID] = index
	return index, nil
}

func textTokens(texts []string) [][]string {
	tokens := make([][]string, 0, len(texts))
	for _, text := range texts {
		tokens = append(tokens, tokenize(text))
	}
	return tokens
}

func (s *TaskService) searchIndex(index *taskIndex, query string, topK int) []RetrievalHit {
	if index == nil || len(index.Chunks) == 0 {
		return nil
	}
	if topK <= 0 {
		topK = 5
	}
	if topK > 20 {
		topK = 20
	}
	queryTokens := tokenize(query)
	bm25Hits := index.BM25.Search(queryTokens, 30)
	bm25Scores := make(map[int]float64, len(bm25Hits))
	for _, hit := range bm25Hits {
		bm25Scores[hit.Chunk] = hit.Score
	}

	vectorScores := make(map[int]float64)
	if len(index.Vectors) > 0 && s.embedder.Config.Enabled {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		vectors, err := s.embedder.Embed(ctx, []string{query})
		cancel()
		if err == nil && len(vectors) == 1 {
			type scored struct {
				chunk int
				score float64
			}
			scoredVectors := make([]scored, 0, len(index.Vectors))
			for chunk, vector := range index.Vectors {
				scoredVectors = append(scoredVectors, scored{chunk: chunk, score: cosineSimilarity(vectors[0], vector)})
			}
			sort.SliceStable(scoredVectors, func(left, right int) bool {
				return scoredVectors[left].score > scoredVectors[right].score
			})
			for rank, item := range scoredVectors {
				if rank >= 30 {
					break
				}
				vectorScores[item.chunk] = item.score
			}
		} else if err != nil {
			s.logger.Printf("查询向量化失败，已降级为 BM25：%v", err)
		}
	}

	rrfScores := make(map[int]float64)
	for rank, hit := range bm25Hits {
		rrfScores[hit.Chunk] += 1 / float64(retrievalRankConstant+rank+1)
	}
	vectorOrder := make([]int, 0, len(vectorScores))
	for chunk := range vectorScores {
		vectorOrder = append(vectorOrder, chunk)
	}
	sort.SliceStable(vectorOrder, func(left, right int) bool {
		return vectorScores[vectorOrder[left]] > vectorScores[vectorOrder[right]]
	})
	for rank, chunk := range vectorOrder {
		rrfScores[chunk] += 1 / float64(retrievalRankConstant+rank+1)
	}

	candidates := make([]RetrievalHit, 0, len(rrfScores))
	for chunk, score := range rrfScores {
		if chunk < 0 || chunk >= len(index.Chunks) {
			continue
		}
		item := index.Chunks[chunk]
		candidates = append(candidates, RetrievalHit{
			ChunkID:    item.ID,
			Text:       index.Texts[chunk],
			Start:      item.Start,
			End:        item.End,
			SegmentIDs: item.SegmentIDs,
			BM25:       bm25Scores[chunk],
			Vector:     vectorScores[chunk],
			RRF:        score,
			ChunkIndex: chunk,
		})
	}
	sort.SliceStable(candidates, func(left, right int) bool {
		return candidates[left].RRF > candidates[right].RRF
	})
	candidateLimit := envInt("RETRIEVAL_TOP_K", 20)
	if candidateLimit < topK {
		candidateLimit = topK
	}
	if len(candidates) > candidateLimit {
		candidates = candidates[:candidateLimit]
	}

	if s.reranker.Config.Enabled && len(candidates) > 0 {
		documents := make([]string, 0, len(candidates))
		for _, candidate := range candidates {
			documents = append(documents, candidate.Text)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		reranked, err := s.reranker.Rerank(ctx, query, documents, topK)
		cancel()
		if err == nil {
			result := make([]RetrievalHit, 0, len(reranked))
			minimum := 0.0
			for _, hit := range reranked {
				candidate := candidates[hit.Index]
				candidate.Rerank = hit.Score
				if hit.Score >= minimum {
					result = append(result, candidate)
				}
			}
			return result
		}
		s.logger.Printf("rerank 失败，已回退为 RRF：%v", err)
	}
	if len(candidates) > topK {
		candidates = candidates[:topK]
	}
	return candidates
}

func (index *taskIndex) evidenceSegments(hits []RetrievalHit) []Segment {
	seen := make(map[string]struct{})
	evidence := make([]Segment, 0)
	for _, hit := range hits {
		if hit.ChunkIndex < 0 || hit.ChunkIndex >= len(index.Chunks) {
			continue
		}
		for _, id := range index.Chunks[hit.ChunkIndex].SegmentIDs {
			if _, ok := seen[id]; ok {
				continue
			}
			if segment, ok := index.ByID[id]; ok {
				seen[id] = struct{}{}
				evidence = append(evidence, segment)
			}
		}
	}
	return evidence
}

func (index *taskIndex) contextSegments(hits []RetrievalHit) []Segment {
	selected := make(map[string]struct{})
	tokens := 0
	addChunk := func(chunkIndex int) {
		if chunkIndex < 0 || chunkIndex >= len(index.Chunks) {
			return
		}
		for _, id := range index.Chunks[chunkIndex].SegmentIDs {
			if _, ok := selected[id]; ok {
				continue
			}
			segment, ok := index.ByID[id]
			if !ok {
				continue
			}
			selected[id] = struct{}{}
			tokens += estimateTokens(segment.Text)
		}
	}
	for _, hit := range hits {
		addChunk(hit.ChunkIndex)
	}
	if tokens < retrievalContextTokens {
		for _, hit := range hits {
			addChunk(hit.ChunkIndex - 1)
			addChunk(hit.ChunkIndex + 1)
			if tokens >= retrievalContextTokens {
				break
			}
		}
	}
	context := make([]Segment, 0, len(selected))
	for _, segment := range index.Segments {
		if _, ok := selected[segment.ID]; ok {
			context = append(context, segment)
		}
	}
	return context
}

func (s *TaskService) Search(taskID, query string, topK int) ([]RetrievalHit, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, badRequest("请输入检索问题")
	}
	if runeLength(query) > 1000 {
		return nil, badRequest("问题最多 1,000 字符")
	}
	if s.rag != nil {
		s.mu.Lock()
		task := s.records[taskID]
		s.mu.Unlock()
		if task != nil {
			if err := s.ensureRAGIndexed(taskID); err == nil {
				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				hits, searchErr := s.rag.Search(ctx, task, query, topK)
				cancel()
				if searchErr == nil {
					return hits, nil
				}
				s.logger.Printf("Elasticsearch 检索失败，回退为本地检索：%v", searchErr)
			} else {
				s.logger.Printf("RAG 索引准备失败，回退为本地检索：%v", err)
			}
		}
	}
	index, err := s.ensureIndex(taskID)
	if err != nil {
		return nil, err
	}
	return s.searchIndex(index, query, topK), nil
}

func (s *TaskService) Chunks(taskID string) ([]Chunk, error) {
	s.mu.Lock()
	task := s.records[taskID]
	if task == nil {
		s.mu.Unlock()
		return nil, notFound("没有找到这个任务")
	}
	if len(task.Chunks) > 0 && task.ChunkerVersion == chunkerVersion {
		chunks := make([]Chunk, len(task.Chunks))
		copy(chunks, task.Chunks)
		s.mu.Unlock()
		return chunks, nil
	}
	segments := make([]Segment, len(task.Segments))
	copy(segments, task.Segments)
	s.mu.Unlock()

	chunks := buildChunks(segments, loadChunkOptions())
	s.persistChunks(taskID, chunks)
	return chunks, nil
}

func (s *TaskService) retrievalConfig() RetrievalCapabilities {
	return RetrievalCapabilities{
		EmbeddingConfigured: s.embedder.Config.Enabled,
		RerankConfigured:    s.reranker.Config.Enabled,
		ChunkerVersion:      chunkerVersion,
	}
}
