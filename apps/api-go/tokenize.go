package main

import (
	"strings"
	"unicode"
)

func isCJK(char rune) bool {
	return unicode.Is(unicode.Han, char) || unicode.Is(unicode.Hiragana, char) ||
		unicode.Is(unicode.Katakana, char) || unicode.Is(unicode.Hangul, char)
}

// tokenize uses CJK bigrams plus ASCII/letter words. It is deliberately small so
// BM25 works without pulling a dictionary or a tokenizer service into the demo.
func tokenize(text string) []string {
	runes := []rune(strings.ToLower(text))
	tokens := make([]string, 0, len(runes)/2)
	for index := 0; index < len(runes); {
		char := runes[index]
		if isCJK(char) {
			start := index
			for index < len(runes) && isCJK(runes[index]) {
				index++
			}
			if index-start == 1 {
				tokens = append(tokens, string(runes[start:index]))
				continue
			}
			for cursor := start; cursor+1 < index; cursor += 2 {
				tokens = append(tokens, string(runes[cursor:cursor+2]))
			}
			continue
		}
		if unicode.IsLetter(char) || unicode.IsDigit(char) {
			start := index
			for index < len(runes) && (unicode.IsLetter(runes[index]) || unicode.IsDigit(runes[index])) {
				index++
			}
			tokens = append(tokens, string(runes[start:index]))
			continue
		}
		index++
	}
	return tokens
}
