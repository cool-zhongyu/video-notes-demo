package main

import (
	"bytes"
	"encoding/json"
	"time"
)

const maxTranscriptCharacters = 60000

type TaskStatus string

const (
	statusAwaitingTranscript TaskStatus = "awaiting_transcript"
	statusQueued             TaskStatus = "queued"
	statusProcessing         TaskStatus = "processing"
	statusCompleted          TaskStatus = "completed"
	statusFailed             TaskStatus = "failed"
)

type Segment struct {
	ID    string   `json:"id"`
	Start *float64 `json:"start"`
	End   *float64 `json:"end"`
	Text  string   `json:"text"`
}

type Evidence struct {
	Text        string   `json:"text"`
	EvidenceIDs []string `json:"evidenceIds"`
	Start       *float64 `json:"start"`
}

type Chapter struct {
	Text        string   `json:"text"`
	EvidenceIDs []string `json:"evidenceIds"`
	Start       *float64 `json:"start"`
	Title       string   `json:"title"`
	Points      []string `json:"points,omitempty"`
}

type KeyTerm struct {
	Term        string   `json:"term"`
	Definition  string   `json:"definition"`
	EvidenceIDs []string `json:"evidenceIds,omitempty"`
	Start       *float64 `json:"start,omitempty"`
}

type Chunk struct {
	ID         string   `json:"id"`
	Ordinal    int      `json:"ordinal"`
	SegmentIDs []string `json:"segmentIds"`
	Start      *float64 `json:"start"`
	End        *float64 `json:"end"`
	Tokens     int      `json:"tokens"`
}

type Citation struct {
	SegmentID string `json:"segmentId"`
	Quote     string `json:"quote"`
	Verified  bool   `json:"verified"`
}

type Summary struct {
	Overview   string     `json:"overview"`
	Highlights []Evidence `json:"highlights"`
	Chapters   []Chapter  `json:"chapters"`
	Mode       string     `json:"mode"`
	TLDR       string     `json:"tldr,omitempty"`
	KeyTerms   []KeyTerm  `json:"keyTerms,omitempty"`
	DurationMs int64      `json:"durationMs,omitempty"`
}

type Task struct {
	ID               string     `json:"id"`
	Title            string     `json:"title"`
	URL              *string    `json:"url,omitempty"`
	Platform         string     `json:"platform"`
	Status           TaskStatus `json:"status"`
	Progress         int        `json:"progress"`
	Message          string     `json:"message"`
	CreatedAt        string     `json:"createdAt"`
	UpdatedAt        string     `json:"updatedAt"`
	SegmentCount     int        `json:"segmentCount"`
	HasTimestamps    bool       `json:"hasTimestamps"`
	TranscriptSource *string    `json:"transcriptSource,omitempty"`
	SubtitleLanguage *string    `json:"subtitleLanguage,omitempty"`
	TimestampSource  *string    `json:"timestampSource,omitempty"`
	Summary          *Summary   `json:"summary,omitempty"`
	SubtitleCached   bool       `json:"subtitleCached,omitempty"`
	VideoParsedAt    string     `json:"videoParsedAt,omitempty"`
	VideoCheckedAt   string     `json:"videoCheckedAt,omitempty"`
	VideoModified    bool       `json:"videoModified,omitempty"`
}

// StoredTask is the on-disk shape: the public task plus fields only the server needs.
type StoredTask struct {
	Task
	Segments        []Segment `json:"segments"`
	Source          string    `json:"source"`
	Chunks          []Chunk   `json:"chunks,omitempty"`
	ChunkerVersion  string    `json:"chunkerVersion,omitempty"`
	RAGVideoID      string    `json:"ragVideoId,omitempty"`
	RAGSubtitlePath string    `json:"ragSubtitlePath,omitempty"`
	RAGIndexedHash  string    `json:"ragIndexedHash,omitempty"`
	RAGIndexedAt    string    `json:"ragIndexedAt,omitempty"`
}

type Answer struct {
	Text        string     `json:"text"`
	EvidenceIDs []string   `json:"evidenceIds"`
	Evidence    []Segment  `json:"evidence"`
	Mode        string     `json:"mode"`
	Confidence  float64    `json:"confidence,omitempty"`
	Citations   []Citation `json:"citations,omitempty"`
	DurationMs  int64      `json:"durationMs,omitempty"`
}

type QAMessage struct {
	ID         string  `json:"id"`
	TaskID     string  `json:"-"`
	Role       string  `json:"role"`
	Text       string  `json:"text"`
	Answer     *Answer `json:"answer,omitempty"`
	DurationMs int64   `json:"durationMs,omitempty"`
	CreatedAt  string  `json:"createdAt"`
}

type CreateTaskInput struct {
	Source     string  `json:"source"`
	URL        *string `json:"url"`
	Title      *string `json:"title"`
	Transcript *string `json:"transcript"`
}

type VideoSource struct {
	URL      string
	Platform string
}

type AcquiredContent struct {
	Title            string
	Segments         []Segment
	TranscriptSource string
	SubtitleLanguage string
	TimestampSource  string
}

type MediaCapabilities struct {
	YtDlpAvailable  bool `json:"ytDlpAvailable"`
	FfmpegAvailable bool `json:"ffmpegAvailable"`
	AsrConfigured   bool `json:"asrConfigured"`
}

type RetrievalCapabilities struct {
	EmbeddingConfigured bool   `json:"embeddingConfigured"`
	RerankConfigured    bool   `json:"rerankConfigured"`
	ChunkerVersion      string `json:"chunkerVersion"`
	Backend             string `json:"backend"`
	Database            string `json:"database"`
}

type Health struct {
	OK                      bool                  `json:"ok"`
	AIEnabled               bool                  `json:"aiEnabled"`
	Queue                   string                `json:"queue"`
	MaxTranscriptCharacters int                   `json:"maxTranscriptCharacters"`
	Acquisition             MediaCapabilities     `json:"acquisition"`
	Retrieval               RetrievalCapabilities `json:"retrieval"`
}

func nowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

func ptr[T any](value T) *T {
	return &value
}

func stringPtr(value string) *string {
	return &value
}

func hasAnyTimestamp(segments []Segment) bool {
	for _, segment := range segments {
		if segment.Start != nil {
			return true
		}
	}
	return false
}

// marshalJSON keeps Chinese text readable and matches JSON.stringify's lack of HTML escaping.
func marshalJSON(value any, indent bool) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if indent {
		encoder.SetIndent("", "  ")
	}
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buffer.Bytes(), "\n"), nil
}
