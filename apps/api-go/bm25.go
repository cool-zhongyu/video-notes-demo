package main

import (
	"math"
	"sort"
)

const (
	bm25K1 = 1.2
	bm25B  = 0.75
)

type bm25Doc struct {
	Chunk  int
	Length int
	Terms  map[string]int
}

type bm25Index struct {
	Docs  []bm25Doc
	DF    map[string]int
	AvgDL float64
}

type bm25Hit struct {
	Chunk int
	Score float64
}

func newBM25(texts [][]string) *bm25Index {
	index := &bm25Index{Docs: make([]bm25Doc, 0, len(texts)), DF: make(map[string]int)}
	totalLength := 0
	for chunk, tokens := range texts {
		terms := make(map[string]int, len(tokens))
		for _, token := range tokens {
			terms[token]++
		}
		for term := range terms {
			index.DF[term]++
		}
		index.Docs = append(index.Docs, bm25Doc{Chunk: chunk, Length: len(tokens), Terms: terms})
		totalLength += len(tokens)
	}
	if len(texts) > 0 {
		index.AvgDL = float64(totalLength) / float64(len(texts))
	}
	return index
}

func (index *bm25Index) Search(query []string, topK int) []bm25Hit {
	if index == nil || len(index.Docs) == 0 || len(query) == 0 {
		return nil
	}
	total := float64(len(index.Docs))
	if index.AvgDL <= 0 {
		index.AvgDL = 1
	}
	hits := make([]bm25Hit, 0, len(index.Docs))
	for _, doc := range index.Docs {
		score := 0.0
		for _, token := range query {
			frequency := float64(doc.Terms[token])
			if frequency == 0 {
				continue
			}
			df := float64(index.DF[token])
			idf := math.Log(1 + (total-df+0.5)/(df+0.5))
			lengthFactor := 1 - bm25B + bm25B*float64(doc.Length)/index.AvgDL
			score += idf * frequency * (bm25K1 + 1) / (frequency + bm25K1*lengthFactor)
		}
		if score > 0 {
			hits = append(hits, bm25Hit{Chunk: doc.Chunk, Score: score})
		}
	}
	sort.SliceStable(hits, func(left, right int) bool {
		return hits[left].Score > hits[right].Score
	})
	if topK > 0 && len(hits) > topK {
		hits = hits[:topK]
	}
	return hits
}
