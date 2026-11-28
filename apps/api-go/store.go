package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type AcquireFunc func(url string, progress func(message string, percent int) error) (AcquiredContent, error)

type TaskService struct {
	mu         sync.Mutex
	records    map[string]*StoredTask
	order      []string
	directory  string
	file       string
	saveMu     sync.Mutex
	media      AcquireFunc
	metadataFn MetadataFunc
	videoLocks sync.Map
	intel      *Intelligence
	embedder   *embeddingClient
	reranker   *rerankClient
	indexMu    sync.Mutex
	indexes    map[string]*taskIndex
	qaMessages map[string][]QAMessage
	notes      *noteHub
	db         *database
	rag        *ragService
	ragMu      sync.Mutex
	wake       chan struct{}
	done       chan struct{}
	closeOnce  sync.Once
	wg         sync.WaitGroup
	closing    bool
	logger     *log.Logger
}

func NewTaskService(directory string, media AcquireFunc) (*TaskService, error) {
	if directory == "" {
		directory = "./data"
	}
	absolute, err := filepath.Abs(directory)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(absolute, 0o755); err != nil {
		return nil, err
	}
	var metadataFn MetadataFunc
	if media == nil {
		acquirer := NewMediaAcquirer()
		media = acquirer.Acquire
		metadataFn = acquirer.Metadata
	}
	service := &TaskService{
		records:    make(map[string]*StoredTask),
		directory:  absolute,
		file:       filepath.Join(absolute, "tasks.json"),
		media:      media,
		metadataFn: metadataFn,
		intel:      &Intelligence{},
		embedder:   newEmbeddingClient(loadEmbeddingConfig()),
		reranker:   newRerankClient(loadRerankConfig()),
		indexes:    make(map[string]*taskIndex),
		qaMessages: make(map[string][]QAMessage),
		notes:      newNoteHub(),
		wake:       make(chan struct{}, 1),
		done:       make(chan struct{}),
		logger:     log.New(os.Stdout, "", 0),
	}
	initCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	rag, err := newRAGService(initCtx, absolute, service.embedder, service.reranker, service.logger)
	cancel()
	if err != nil {
		return nil, err
	}
	service.rag = rag
	if rag != nil {
		service.db = rag.db
	}
	if err := service.load(); err != nil {
		service.Close()
		return nil, err
	}
	service.wg.Add(1)
	go service.loop()
	service.schedule()
	if rag != nil {
		go service.backfillRAG()
	}
	return service, nil
}

func (s *TaskService) load() error {
	var records []*StoredTask
	if s.db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		loaded, err := s.db.LoadTasks(ctx)
		cancel()
		if err != nil {
			return fmt.Errorf("读取数据库任务失败: %w", err)
		}
		records = loaded
	}
	if len(records) == 0 {
		legacy, err := s.loadFile()
		if err != nil {
			return err
		}
		records = legacy
		if s.db != nil && len(records) > 0 {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err := s.db.SaveTasks(ctx, records)
			cancel()
			if err != nil {
				return fmt.Errorf("迁移历史任务到数据库失败: %w", err)
			}
			s.logger.Printf("已将 %d 个历史任务迁移到 PostgreSQL", len(records))
		}
	}
	for _, task := range records {
		if task == nil || task.ID == "" || task.Segments == nil {
			return errors.New("任务数据缺少必要字段")
		}
		if task.Status == statusProcessing {
			task.Status = statusQueued
			task.Message = "服务重启，已重新排队"
		}
		s.records[task.ID] = task
		s.order = append(s.order, task.ID)
	}
	return nil
}

func (s *TaskService) loadFile() ([]*StoredTask, error) {
	data, err := os.ReadFile(s.file)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if !strings.HasPrefix(strings.TrimSpace(string(data)), "[") {
		return nil, errors.New("任务文件格式不正确")
	}
	var records []*StoredTask
	if err := json.Unmarshal(data, &records); err != nil {
		return nil, fmt.Errorf("任务文件格式不正确: %w", err)
	}
	return records, nil
}

func newID() string {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return fmt.Sprintf("task-%d", time.Now().UnixNano())
	}
	bytes[6] = (bytes[6] & 0x0f) | 0x40
	bytes[8] = (bytes[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", bytes[0:4], bytes[4:6], bytes[6:8], bytes[8:10], bytes[10:16])
}

// save writes the newest snapshot atomically; saveMu keeps renames in call order.
func (s *TaskService) save() error {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.mu.Lock()
	list := make([]*StoredTask, 0, len(s.order))
	for _, id := range s.order {
		list = append(list, s.records[id])
	}
	s.mu.Unlock()
	if s.db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := s.db.SaveTasks(ctx, list)
		cancel()
		if err != nil {
			return err
		}
	}
	data, err := marshalJSON(list, true)
	if err != nil {
		return err
	}
	temporary := s.file + ".tmp"
	if err := os.WriteFile(temporary, data, 0o644); err != nil {
		if s.db != nil {
			s.logger.Printf("任务 JSON 备份写入失败：%v", err)
			return nil
		}
		return err
	}
	if err := os.Rename(temporary, s.file); err != nil {
		if s.db != nil {
			s.logger.Printf("任务 JSON 备份写入失败：%v", err)
			return nil
		}
		return err
	}
	return nil
}

func (s *TaskService) schedule() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *TaskService) Close() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closing = true
		s.mu.Unlock()
		close(s.done)
		s.wg.Wait()
		s.ragMu.Lock()
		if s.rag != nil {
			s.rag.Close()
		}
		s.ragMu.Unlock()
	})
}

func (s *TaskService) isClosing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closing
}

func (s *TaskService) loop() {
	defer s.wg.Done()
	for {
		select {
		case <-s.done:
			return
		case <-s.wake:
		}
		for {
			if s.isClosing() {
				return
			}
			task := s.takeNext()
			if task == nil {
				break
			}
			s.process(task)
		}
	}
}

func (s *TaskService) takeNext() *StoredTask {
	s.mu.Lock()
	var task *StoredTask
	for _, id := range s.order {
		record := s.records[id]
		if record.Status == statusQueued {
			task = record
			break
		}
	}
	if task != nil {
		task.Status = statusProcessing
		task.Progress = 10
		task.Message = "正在整理字幕"
		task.UpdatedAt = nowISO()
	}
	s.mu.Unlock()
	if task != nil {
		if err := s.save(); err != nil {
			s.logger.Printf("任务存储失败：%v", err)
		}
	}
	return task
}

func (s *TaskService) process(task *StoredTask) {
	if len(task.Segments) == 0 && task.Source == "link" && task.URL != nil {
		acquired, outcome, err := s.acquireForTask(task)
		if err == nil && len(acquired.Segments) == 0 {
			err = errors.New("没有获得可用的视频内容")
		}
		if err != nil {
			s.mu.Lock()
			task.Status = statusAwaitingTranscript
			task.Progress = 0
			task.Message = fmt.Sprintf("自动读取未完成：%s。也可手动导入字幕。", err.Error())
			task.UpdatedAt = nowISO()
			s.mu.Unlock()
			if saveErr := s.save(); saveErr != nil {
				s.logger.Printf("任务存储失败：%v", saveErr)
			}
			return
		}
		s.mu.Lock()
		task.Segments = acquired.Segments
		task.Chunks = nil
		task.ChunkerVersion = ""
		task.RAGVideoID = ""
		task.RAGSubtitlePath = ""
		task.RAGIndexedHash = ""
		task.RAGIndexedAt = ""
		task.SubtitleCached = outcome.Cached
		task.VideoModified = outcome.Modified
		task.VideoParsedAt = outcome.ParsedAt
		task.VideoCheckedAt = outcome.CheckedAt
		task.TranscriptSource = stringPtr(acquired.TranscriptSource)
		task.TimestampSource = stringPtr(acquired.TimestampSource)
		if acquired.SubtitleLanguage != "" {
			task.SubtitleLanguage = stringPtr(acquired.SubtitleLanguage)
		} else {
			task.SubtitleLanguage = nil
		}
		if acquired.Title != "" {
			task.Title = acquired.Title
		}
		task.SegmentCount = len(acquired.Segments)
		task.HasTimestamps = hasAnyTimestamp(acquired.Segments)
		task.Progress = 40
		task.Message = cacheStatusMessage(outcome)
		task.UpdatedAt = nowISO()
		s.mu.Unlock()
		s.cacheAcquired(task, outcome)
		s.invalidateIndex(task.ID)
		if saveErr := s.save(); saveErr != nil {
			s.logger.Printf("任务存储失败：%v", saveErr)
		}
	}

	summary, err := s.intel.SummarizeStream(task.Segments, func(done, total int) error {
		message := "正在按原文生成摘录"
		if s.intel.Enabled() && task.Source != "sample" {
			message = fmt.Sprintf("正在生成 AI 摘要（%d/%d）", done, total)
		}
		s.mu.Lock()
		task.Progress = int(math.Round(45 + 45*float64(done)/float64(total)))
		task.Message = message
		task.UpdatedAt = nowISO()
		s.mu.Unlock()
		return s.save()
	}, task.Source == "sample", func(text string) error {
		s.notes.publish(task.ID, text)
		return nil
	})
	if err != nil {
		s.mu.Lock()
		task.Status = statusFailed
		task.Message = err.Error()
		task.UpdatedAt = nowISO()
		s.mu.Unlock()
		if saveErr := s.save(); saveErr != nil {
			s.logger.Printf("任务存储失败：%v", saveErr)
		}
		return
	}

	s.mu.Lock()
	task.Summary = summary
	task.Progress = 92
	task.Message = "正在写入检索库"
	task.UpdatedAt = nowISO()
	s.mu.Unlock()
	if saveErr := s.save(); saveErr != nil {
		s.logger.Printf("任务存储失败：%v", saveErr)
	}

	ragErr := s.indexRAG(task)

	s.mu.Lock()
	task.Status = statusCompleted
	task.Progress = 100
	if summary.Mode == "ai" {
		task.Message = "AI 摘要已完成"
	} else {
		task.Message = "原文摘录已完成（未调用模型）"
	}
	if ragErr != nil {
		task.Message += "（检索库写入失败）"
	}
	task.UpdatedAt = nowISO()
	s.mu.Unlock()
	if saveErr := s.save(); saveErr != nil {
		s.logger.Printf("任务存储失败：%v", saveErr)
	}
}

func (s *TaskService) publicTask(task *StoredTask) Task {
	copy := task.Task
	return copy
}

func (s *TaskService) List() []Task {
	s.mu.Lock()
	tasks := make([]Task, 0, len(s.order))
	for _, id := range s.order {
		tasks = append(tasks, s.publicTask(s.records[id]))
	}
	s.mu.Unlock()
	sort.SliceStable(tasks, func(left, right int) bool {
		return tasks[left].CreatedAt > tasks[right].CreatedAt
	})
	return tasks
}

func (s *TaskService) record(id string) (*StoredTask, error) {
	task, ok := s.records[id]
	if !ok {
		return nil, notFound("没有找到这个任务")
	}
	return task, nil
}

func (s *TaskService) Get(id string) (Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, err := s.record(id)
	if err != nil {
		return Task{}, err
	}
	return s.publicTask(task), nil
}

func (s *TaskService) Transcript(id string) ([]Segment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, err := s.record(id)
	if err != nil {
		return nil, err
	}
	segments := make([]Segment, len(task.Segments))
	copy(segments, task.Segments)
	return segments, nil
}

func (s *TaskService) Config() Health {
	retrieval := s.retrievalConfig()
	if s.rag != nil {
		retrieval.Backend = "elasticsearch"
		retrieval.Database = "postgres"
	} else {
		retrieval.Backend = "local"
		retrieval.Database = "file"
	}
	return Health{
		OK:                      true,
		AIEnabled:               s.intel.Enabled(),
		Queue:                   "local-persistent",
		MaxTranscriptCharacters: maxTranscriptCharacters,
		Acquisition:             mediaCapabilities(),
		Retrieval:               retrieval,
	}
}

func (s *TaskService) Create(input CreateTaskInput) (Task, error) {
	source, urlValue, title, transcript, err := validateCreate(input)
	if err != nil {
		return Task{}, err
	}
	var identified *VideoSource
	if source == "link" || (urlValue != nil && *urlValue != "") {
		value := ""
		if urlValue != nil {
			value = *urlValue
		}
		found, err := identifyVideo(value)
		if err != nil {
			return Task{}, err
		}
		identified = &found
	}
	if source == "manual" && transcript == "" {
		return Task{}, badRequest("请先粘贴字幕")
	}
	var segments []Segment
	if source == "sample" {
		segments, err = parseTranscript(sampleTranscript)
		if err != nil {
			return Task{}, err
		}
	} else if transcript != "" {
		segments, err = parseTranscript(transcript)
		if err != nil {
			return Task{}, err
		}
	}
	if segments == nil {
		segments = make([]Segment, 0)
	}

	stamp := nowISO()
	task := &StoredTask{Source: source, Segments: segments}
	task.ID = newID()
	task.CreatedAt = stamp
	task.UpdatedAt = stamp
	task.Status = statusQueued
	task.Progress = 0
	task.SegmentCount = len(segments)
	task.HasTimestamps = hasAnyTimestamp(segments)
	if source == "sample" {
		task.Title = "演示：如何构建视频笔记"
	} else if title != nil && *title != "" {
		task.Title = *title
	} else if identified != nil {
		task.Title = "分享的视频"
	} else {
		task.Title = "导入的字幕"
	}
	if identified != nil {
		task.URL = stringPtr(identified.URL)
		task.Platform = identified.Platform
	} else if source == "sample" {
		task.Platform = "sample"
	} else {
		task.Platform = "import"
	}
	if source == "sample" {
		task.TranscriptSource = stringPtr("sample")
	} else if len(segments) > 0 {
		task.TranscriptSource = stringPtr("manual")
	}
	if hasAnyTimestamp(segments) {
		task.TimestampSource = stringPtr("platform")
	} else {
		task.TimestampSource = stringPtr("unavailable")
	}
	if len(segments) > 0 {
		task.Message = "已加入处理队列"
	} else {
		task.Message = "已收到链接，将优先读取字幕，无字幕时尝试音轨转写"
	}

	s.mu.Lock()
	if len(s.records) >= 100 {
		s.mu.Unlock()
		return Task{}, badRequest("演示服务最多保存 100 个任务，请先归档 data 目录再重新启动")
	}
	s.records[task.ID] = task
	s.order = append(s.order, task.ID)
	result := s.publicTask(task)
	s.mu.Unlock()
	if err := s.save(); err != nil {
		return Task{}, err
	}
	s.schedule()
	return result, nil
}

func (s *TaskService) AttachTranscript(id string, transcript *string) (Task, error) {
	value, err := textField(transcript)
	if err != nil {
		return Task{}, err
	}
	s.mu.Lock()
	task, err := s.record(id)
	if err != nil {
		s.mu.Unlock()
		return Task{}, err
	}
	if task.Status != statusAwaitingTranscript && task.Status != statusFailed {
		s.mu.Unlock()
		return Task{}, badRequest("只能为等待字幕或失败的任务导入字幕")
	}
	s.mu.Unlock()
	segments, err := parseTranscript(value)
	if err != nil {
		return Task{}, err
	}
	s.mu.Lock()
	task.Segments = segments
	task.Chunks = nil
	task.ChunkerVersion = ""
	task.RAGVideoID = ""
	task.RAGSubtitlePath = ""
	task.RAGIndexedHash = ""
	task.RAGIndexedAt = ""
	task.SegmentCount = len(segments)
	task.HasTimestamps = hasAnyTimestamp(segments)
	task.TranscriptSource = stringPtr("manual")
	if task.HasTimestamps {
		task.TimestampSource = stringPtr("platform")
	} else {
		task.TimestampSource = stringPtr("unavailable")
	}
	task.Status = statusQueued
	task.Progress = 0
	task.Message = "字幕已导入，等待处理"
	task.UpdatedAt = nowISO()
	task.SubtitleLanguage = nil
	task.Summary = nil
	result := s.publicTask(task)
	s.mu.Unlock()
	if err := s.save(); err != nil {
		return Task{}, err
	}
	s.invalidateIndex(id)
	s.schedule()
	return result, nil
}

func (s *TaskService) Resummarize(id string) (Task, error) {
	s.mu.Lock()
	task, err := s.record(id)
	if err != nil {
		s.mu.Unlock()
		return Task{}, err
	}
	if task.Status != statusCompleted {
		s.mu.Unlock()
		return Task{}, badRequest("只能重新整理已完成的任务")
	}
	if len(task.Segments) == 0 {
		s.mu.Unlock()
		return Task{}, badRequest("这个任务没有可用的字幕")
	}
	task.Status = statusQueued
	task.Progress = 0
	task.Message = "已加入重新整理队列"
	task.Summary = nil
	task.UpdatedAt = nowISO()
	result := s.publicTask(task)
	s.mu.Unlock()
	if err := s.save(); err != nil {
		return Task{}, err
	}
	s.schedule()
	return result, nil
}

func (s *TaskService) Retry(id string) (Task, error) {
	s.mu.Lock()
	task, err := s.record(id)
	if err != nil {
		s.mu.Unlock()
		return Task{}, err
	}
	if task.Status != statusAwaitingTranscript && task.Status != statusFailed {
		s.mu.Unlock()
		return Task{}, badRequest("只能重试读取失败或等待字幕的任务")
	}
	if task.URL == nil || task.Source != "link" {
		s.mu.Unlock()
		return Task{}, badRequest("这个任务没有可自动读取的视频链接，请重新导入字幕")
	}
	task.Status = statusQueued
	task.Progress = 0
	task.Message = "已重新排队"
	task.UpdatedAt = nowISO()
	task.Summary = nil
	result := s.publicTask(task)
	s.mu.Unlock()
	if err := s.save(); err != nil {
		return Task{}, err
	}
	s.schedule()
	return result, nil
}

func (s *TaskService) Reindex(id string) (Task, error) {
	if s.rag == nil {
		return Task{}, badRequest("RAG 存储未启用，请配置 PostgreSQL 和 Elasticsearch")
	}
	s.mu.Lock()
	task, err := s.record(id)
	if err != nil {
		s.mu.Unlock()
		return Task{}, err
	}
	if task.Status != statusCompleted {
		s.mu.Unlock()
		return Task{}, badRequest("只能重新索引已完成的任务")
	}
	task.RAGIndexedHash = ""
	task.RAGIndexedAt = ""
	task.RAGSubtitlePath = ""
	task.UpdatedAt = nowISO()
	result := s.publicTask(task)
	s.mu.Unlock()
	if err := s.save(); err != nil {
		return Task{}, err
	}
	if err := s.indexRAG(task); err != nil {
		return result, err
	}
	return s.Get(id)
}

func (s *TaskService) Question(id string, question *string) (Answer, error) {
	value, err := requiredQuestion(question)
	if err != nil {
		return Answer{}, err
	}
	s.mu.Lock()
	task, err := s.record(id)
	if err != nil {
		s.mu.Unlock()
		return Answer{}, err
	}
	if task.Status != statusCompleted {
		s.mu.Unlock()
		return Answer{}, badRequest("请等待摘要生成后再提问")
	}
	segments := make([]Segment, len(task.Segments))
	copy(segments, task.Segments)
	forceExtractive := task.Source == "sample"
	s.mu.Unlock()

	start := time.Now()
	s.recordQAMessage(QAMessage{ID: newID(), TaskID: id, Role: "user", Text: value, CreatedAt: nowISO()})

	if s.rag != nil {
		if ragErr := s.ensureRAGIndexed(id); ragErr == nil {
			ragHits, searchErr := s.rag.Search(context.Background(), task, value, 5)
			if searchErr == nil {
				evidence := segmentsForHits(ragHits, segments)
				contextSegments := chronologicalSegments(ragHits, segments)
				answer, answerErr := s.intel.AnswerRetrieved(value, evidence, contextSegments, forceExtractive, seedFromHits(ragHits))
				if answerErr != nil {
					s.logger.Printf("模型问答失败：%v", answerErr)
					return s.failAnswer(task, answerErr, start)
				}
				return s.finishAnswer(task, answer, start), nil
			}
			s.logger.Printf("Elasticsearch 检索失败，回退为本地检索：%v", searchErr)
		} else {
			s.logger.Printf("RAG 索引准备失败，回退为本地检索：%v", ragErr)
		}
	}

	index, indexErr := s.ensureIndex(id)
	if indexErr != nil {
		s.logger.Printf("检索索引建立失败，回退为关键词检索：%v", indexErr)
		answer, fallbackErr := s.intel.Answer(value, segments, forceExtractive)
		if fallbackErr != nil {
			s.logger.Printf("模型问答失败：%v", fallbackErr)
			return s.failAnswer(task, fallbackErr, start)
		}
		return s.finishAnswer(task, answer, start), nil
	}
	hits := s.searchIndex(index, value, 5)
	evidence := index.evidenceSegments(hits)
	context := index.contextSegments(hits)
	seed := 0.55
	if len(hits) > 0 && hits[0].Rerank > 0 {
		seed = hits[0].Rerank
	}
	answer, err := s.intel.AnswerRetrieved(value, evidence, context, forceExtractive, seed)
	if err != nil {
		s.logger.Printf("模型问答失败：%v", err)
		return s.failAnswer(task, err, start)
	}
	return s.finishAnswer(task, answer, start), nil
}

func (s *TaskService) finishAnswer(task *StoredTask, answer *Answer, start time.Time) Answer {
	answer.DurationMs = int64(maxInt(int(time.Since(start).Milliseconds()), 1))
	s.recordQAMessage(QAMessage{
		ID: newID(), TaskID: task.ID, Role: "assistant", Text: answer.Text,
		Answer: answer, DurationMs: answer.DurationMs, CreatedAt: nowISO(),
	})
	return *answer
}

func (s *TaskService) failAnswer(task *StoredTask, cause error, start time.Time) (Answer, error) {
	duration := int64(maxInt(int(time.Since(start).Milliseconds()), 1))
	text := "回答失败：" + cause.Error()
	s.recordQAMessage(QAMessage{ID: newID(), TaskID: task.ID, Role: "assistant", Text: text, DurationMs: duration, CreatedAt: nowISO()})
	return Answer{}, badRequest(cause.Error())
}

func (s *TaskService) recordQAMessage(message QAMessage) {
	s.mu.Lock()
	s.qaMessages[message.TaskID] = append(s.qaMessages[message.TaskID], message)
	s.mu.Unlock()
	if s.db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.db.SaveQAMessage(ctx, message); err != nil {
		s.logger.Printf("问答记录保存失败：%v", err)
	}
}

func (s *TaskService) SubscribeNotes(id string) (<-chan string, func(), error) {
	s.mu.Lock()
	_, err := s.record(id)
	s.mu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	channel, cancel := s.notes.subscribe(id)
	return channel, cancel, nil
}

func (s *TaskService) Messages(id string) ([]QAMessage, error) {
	s.mu.Lock()
	_, err := s.record(id)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.mu.Unlock()
	if s.db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return s.db.ListQAMessages(ctx, id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	messages := make([]QAMessage, len(s.qaMessages[id]))
	copy(messages, s.qaMessages[id])
	return messages, nil
}
