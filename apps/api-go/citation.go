package main

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

func normalizeForQuote(text string) string {
	var builder strings.Builder
	for _, char := range strings.ToLower(text) {
		if unicode.IsSpace(char) || unicode.IsPunct(char) || unicode.IsSymbol(char) {
			continue
		}
		builder.WriteRune(char)
	}
	return builder.String()
}

// verifyQuote requires the model's quote to be a literal (whitespace/punctuation
// insensitive) substring of the cited subtitle text. It prevents "correct chunk,
// invented sentence" citations.
func verifyQuote(quote string, segments []Segment) bool {
	normalized := normalizeForQuote(quote)
	if utf8.RuneCountInString(normalized) < 6 {
		return false
	}
	var combined strings.Builder
	for _, segment := range segments {
		combined.WriteString(normalizeForQuote(segment.Text))
	}
	return strings.Contains(combined.String(), normalized)
}

func buildCitations(quote string, segments []Segment) []Citation {
	if len(segments) == 0 {
		return nil
	}
	verified := verifyQuote(quote, segments)
	citations := make([]Citation, 0, len(segments))
	for _, segment := range segments {
		citations = append(citations, Citation{SegmentID: segment.ID, Quote: quote, Verified: verified})
	}
	return citations
}

func confidenceFor(seed float64, citations []Citation) float64 {
	if seed < 0 {
		seed = 0
	}
	if seed > 1 {
		seed = 1
	}
	if len(citations) == 0 {
		return 0
	}
	verified := 0
	for _, citation := range citations {
		if citation.Verified {
			verified++
		}
	}
	ratio := float64(verified) / float64(len(citations))
	value := 0.5*seed + 0.5*ratio
	if value > 1 {
		value = 1
	}
	return float64(int(value*100)) / 100
}

func insufficientAnswer(text string) *Answer {
	if strings.TrimSpace(text) == "" {
		text = "字幕中没有找到足够支持这个问题的依据。可以换一个更具体的问法，或先补充字幕。"
	}
	return &Answer{Text: text, Mode: "insufficient", Evidence: []Segment{}, EvidenceIDs: []string{}, Confidence: 0}
}
