package main

import (
	"context"
	"sort"
	"time"
)

// indexRAG builds (if needed) and writes the RAG representations for one task.
// The task status is already completed at this point; failures are logged and
// surfaced through the task message instead of losing the note.
func (s *TaskService) indexRAG(task *StoredTask) error {
	if s.rag == nil || len(task.Segments) == 0 {
		return nil
	}
	s.ragMu.Lock()
	defer s.ragMu.Unlock()

	chunks := task.Chunks
	if len(chunks) == 0 || task.ChunkerVersion != chunkerVersion {
		chunks = buildChunks(task.Segments, loadChunkOptions())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	result, err := s.rag.Index(ctx, task, chunks)
	cancel()
	if err != nil {
		s.logger.Printf("RAG 索引写入失败（%s）：%v", task.ID, err)
		return err
	}
	s.mu.Lock()
	task.Chunks = chunks
	task.ChunkerVersion = chunkerVersion
	task.RAGVideoID = result.VideoID
	task.RAGSubtitlePath = result.SubtitlePath
	task.RAGIndexedHash = result.Hash
	task.RAGIndexedAt = nowISO()
	task.UpdatedAt = nowISO()
	s.mu.Unlock()
	if result.Warning != "" {
		s.logger.Printf("RAG 索引降级（%s）：%s", task.ID, result.Warning)
	}
	if err := s.save(); err != nil {
		s.logger.Printf("RAG 索引元数据保存失败：%v", err)
	}
	return nil
}

func (s *TaskService) ensureRAGIndexed(id string) error {
	if s.rag == nil {
		return errRAGDisabled
	}
	s.mu.Lock()
	task, err := s.record(id)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	if task.RAGIndexedHash != "" {
		s.mu.Unlock()
		return nil
	}
	status := task.Status
	s.mu.Unlock()
	if status != statusCompleted {
		return errRAGDisabled
	}
	return s.indexRAG(task)
}

// backfillRAG indexes existing completed tasks once when the service starts.
// It runs in the background so a slow embedding/ES service does not block startup.
func (s *TaskService) backfillRAG() {
	time.Sleep(1500 * time.Millisecond)
	s.mu.Lock()
	tasks := make([]*StoredTask, 0)
	for _, id := range s.order {
		task := s.records[id]
		if task.Status == statusCompleted && task.RAGIndexedHash == "" && len(task.Segments) > 0 {
			tasks = append(tasks, task)
		}
	}
	s.mu.Unlock()
	// The newest task for a video wins; older tasks share the same subtitle.
	sort.SliceStable(tasks, func(left, right int) bool {
		return tasks[left].CreatedAt > tasks[right].CreatedAt
	})
	indexed := make(map[string]struct{})
	for _, task := range tasks {
		if s.isClosing() {
			return
		}
		videoID := videoIdentityForTask(task).ID
		if _, ok := indexed[videoID]; ok {
			continue
		}
		if err := s.indexRAG(task); err != nil {
			return
		}
		// One current index/subtitle file per video: point older completed tasks
		// for the same link at the latest version instead of re-indexing them.
		s.mu.Lock()
		for _, other := range s.records {
			if other == task || other.Status != statusCompleted || other.RAGIndexedHash != "" {
				continue
			}
			if videoIdentityForTask(other).ID != videoID {
				continue
			}
			other.RAGVideoID = task.RAGVideoID
			other.RAGSubtitlePath = task.RAGSubtitlePath
			other.RAGIndexedHash = task.RAGIndexedHash
			other.RAGIndexedAt = task.RAGIndexedAt
		}
		s.mu.Unlock()
		if err := s.save(); err != nil {
			s.logger.Printf("同步同链接任务的索引信息失败：%v", err)
		}
		indexed[videoID] = struct{}{}
	}
}

func segmentsForHits(hits []RetrievalHit, all []Segment) []Segment {
	byID := segmentMap(all)
	seen := make(map[string]struct{})
	result := make([]Segment, 0)
	for _, hit := range hits {
		for _, id := range hit.SegmentIDs {
			if _, ok := seen[id]; ok {
				continue
			}
			segment, ok := byID[id]
			if !ok {
				continue
			}
			seen[id] = struct{}{}
			result = append(result, segment)
		}
	}
	return result
}

func chronologicalSegments(hits []RetrievalHit, all []Segment) []Segment {
	selected := make(map[string]struct{})
	for _, hit := range hits {
		for _, id := range hit.SegmentIDs {
			selected[id] = struct{}{}
		}
	}
	result := make([]Segment, 0, len(selected))
	for _, segment := range all {
		if _, ok := selected[segment.ID]; ok {
			result = append(result, segment)
		}
	}
	if len(result) == 0 {
		return segmentsForHits(hits, all)
	}
	return result
}

func seedFromHits(hits []RetrievalHit) float64 {
	if len(hits) == 0 {
		return 0
	}
	if hits[0].Rerank > 0 {
		return hits[0].Rerank
	}
	return 0.55
}

var errRAGDisabled = &httpError{Status: 400, Message: "RAG 存储未启用"}
