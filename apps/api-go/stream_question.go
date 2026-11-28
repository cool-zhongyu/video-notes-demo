package main

import (
	"context"
	"time"
)

// QuestionStream mirrors Question but emits incremental text. The client gets
// status/delta events while the model is talking and one final done event with
// the validated Answer (citations and confidence included).
func (s *TaskService) QuestionStream(id string, question *string, emit func(event string, data any) error) error {
	value, err := requiredQuestion(question)
	if err != nil {
		return err
	}
	s.mu.Lock()
	task, err := s.record(id)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	if task.Status != statusCompleted {
		s.mu.Unlock()
		return badRequest("请等待摘要生成后再提问")
	}
	segments := make([]Segment, len(task.Segments))
	copy(segments, task.Segments)
	forceExtractive := task.Source == "sample"
	s.mu.Unlock()

	start := time.Now()
	s.recordQAMessage(QAMessage{ID: newID(), TaskID: id, Role: "user", Text: value, CreatedAt: nowISO()})
	if err := emit("status", map[string]string{"message": "正在检索字幕"}); err != nil {
		return err
	}
	delta := func(text string) error {
		if text == "" {
			return nil
		}
		return emit("delta", map[string]string{"text": text})
	}
	fail := func(cause error) error {
		_, _ = s.failAnswer(task, cause, start)
		return cause
	}

	if s.rag != nil {
		if ragErr := s.ensureRAGIndexed(id); ragErr == nil {
			hits, searchErr := s.rag.Search(context.Background(), task, value, 5)
			if searchErr == nil {
				answer, answerErr := s.intel.AnswerStream(value, segmentsForHits(hits, segments), chronologicalSegments(hits, segments), forceExtractive, seedFromHits(hits), delta)
				if answerErr == nil {
					final := s.finishAnswer(task, answer, start)
					return emit("done", final)
				}
				return fail(answerErr)
			}
			s.logger.Printf("Elasticsearch 流式检索失败，回退为本地检索：%v", searchErr)
		} else {
			s.logger.Printf("RAG 流式索引准备失败，回退为本地检索：%v", ragErr)
		}
	}

	index, indexErr := s.ensureIndex(id)
	if indexErr != nil {
		s.logger.Printf("流式检索索引建立失败，回退为关键词检索：%v", indexErr)
		answer, fallbackErr := s.intel.Answer(value, segments, forceExtractive)
		if fallbackErr != nil {
			return fail(fallbackErr)
		}
		if err := delta(answer.Text); err != nil {
			return err
		}
		final := s.finishAnswer(task, answer, start)
		return emit("done", final)
	}
	hits := s.searchIndex(index, value, 5)
	seed := 0.55
	if len(hits) > 0 && hits[0].Rerank > 0 {
		seed = hits[0].Rerank
	}
	answer, err := s.intel.AnswerStream(value, index.evidenceSegments(hits), index.contextSegments(hits), forceExtractive, seed, delta)
	if err != nil {
		return fail(err)
	}
	final := s.finishAnswer(task, answer, start)
	if err := emit("done", final); err != nil {
		return err
	}
	return nil
}
