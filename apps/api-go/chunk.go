package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode"
)

const chunkerVersion = "chunk-v1"

type chunkOptions struct {
	TargetTokens  int
	MaxTokens     int
	OverlapTokens int
	MinSegments   int
}

func envInt(name string, fallback int) int {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	number, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return number
}

func loadChunkOptions() chunkOptions {
	options := chunkOptions{
		TargetTokens:  envInt("CHUNK_TARGET_TOKENS", 420),
		MaxTokens:     envInt("CHUNK_MAX_TOKENS", 600),
		OverlapTokens: envInt("CHUNK_OVERLAP_TOKENS", 60),
		MinSegments:   envInt("CHUNK_MIN_SEGMENTS", 2),
	}
	if options.TargetTokens < 80 {
		options.TargetTokens = 80
	}
	if options.MaxTokens < options.TargetTokens {
		options.MaxTokens = options.TargetTokens
	}
	if options.OverlapTokens < 0 {
		options.OverlapTokens = 0
	}
	if options.OverlapTokens >= options.TargetTokens {
		options.OverlapTokens = options.TargetTokens / 4
	}
	if options.MinSegments < 1 {
		options.MinSegments = 1
	}
	return options
}

// estimateTokens is a dependency-free approximation: one CJK character is about
// one token, and roughly four other characters make one token.
func estimateTokens(text string) int {
	cjk := 0
	other := 0
	for _, char := range text {
		switch {
		case unicode.Is(unicode.Han, char), unicode.Is(unicode.Hiragana, char),
			unicode.Is(unicode.Katakana, char), unicode.Is(unicode.Hangul, char):
			cjk++
		case unicode.IsSpace(char):
		default:
			other++
		}
	}
	tokens := cjk + (other+3)/4
	if tokens < 1 {
		tokens = 1
	}
	return tokens
}

func endsSentence(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	last := []rune(trimmed)[len([]rune(trimmed))-1]
	return strings.ContainsRune("。！？!?；;…", last)
}

func segmentGap(previous, next Segment) (float64, bool) {
	if previous.End != nil && next.Start != nil {
		return *next.Start - *previous.End, true
	}
	if previous.Start != nil && next.Start != nil {
		return *next.Start - *previous.Start, true
	}
	return 0, false
}

func shouldBreakChunk(segments []Segment, lastIndex, nextIndex int, tokens int, options chunkOptions) bool {
	if tokens >= options.MaxTokens {
		return true
	}
	if gap, ok := segmentGap(segments[lastIndex], segments[nextIndex]); ok && gap > 1.5 {
		return true
	}
	return endsSentence(segments[lastIndex].Text)
}

// buildChunks turns subtitle segments into small retrieval units. It never splits
// a single cue unless the cue alone exceeds MaxTokens.
func buildChunks(segments []Segment, options chunkOptions) []Chunk {
	if len(segments) == 0 {
		return make([]Chunk, 0)
	}
	if options.TargetTokens <= 0 {
		options = loadChunkOptions()
	}
	chunks := make([]Chunk, 0)
	index := 0
	for index < len(segments) {
		start := index
		tokens := 0
		for index < len(segments) {
			tokens += estimateTokens(segments[index].Text)
			index++
			if index >= len(segments) {
				break
			}
			if tokens >= options.MaxTokens {
				break
			}
			if tokens >= options.TargetTokens && index-start >= options.MinSegments && shouldBreakChunk(segments, index-1, index, tokens, options) {
				break
			}
		}
		chunks = append(chunks, makeChunk(len(chunks)+1, segments[start:index]))
		if index < len(segments) && options.OverlapTokens > 0 {
			// Carry the trailing segments into the next chunk, but never rewind to
			// the current chunk's start (which would loop forever).
			back := index
			overlapTokens := 0
			for back > start {
				size := estimateTokens(segments[back-1].Text)
				if overlapTokens+size > options.OverlapTokens {
					break
				}
				back--
				overlapTokens += size
			}
			if back > start && back < index {
				index = back
			}
		}
	}
	return chunks
}

func makeChunk(ordinal int, segments []Segment) Chunk {
	chunk := Chunk{ID: fmt.Sprintf("c%d", ordinal), Ordinal: ordinal, SegmentIDs: make([]string, 0, len(segments))}
	chunk.Tokens = 0
	for position, segment := range segments {
		chunk.SegmentIDs = append(chunk.SegmentIDs, segment.ID)
		chunk.Tokens += estimateTokens(segment.Text)
		if position == 0 {
			chunk.Start = segment.Start
		}
		if segment.End != nil {
			chunk.End = segment.End
		}
	}
	if chunk.End == nil && len(segments) > 0 {
		chunk.End = segments[len(segments)-1].Start
	}
	return chunk
}

func segmentMap(segments []Segment) map[string]Segment {
	byID := make(map[string]Segment, len(segments))
	for _, segment := range segments {
		byID[segment.ID] = segment
	}
	return byID
}

func chunkText(chunk Chunk, byID map[string]Segment) string {
	texts := make([]string, 0, len(chunk.SegmentIDs))
	for _, id := range chunk.SegmentIDs {
		if segment, ok := byID[id]; ok {
			texts = append(texts, segment.Text)
		}
	}
	return strings.Join(texts, " ")
}

func chunksText(chunks []Chunk, byID map[string]Segment) []string {
	texts := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		texts = append(texts, chunkText(chunk, byID))
	}
	return texts
}
