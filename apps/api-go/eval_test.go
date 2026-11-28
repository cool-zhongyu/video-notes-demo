package main

import (
	"strings"
	"testing"
)

// This is the seed of the P0 evaluation harness. It runs entirely locally (BM25)
// so it can gate CI without model keys; add real videos/questions to grow it.
func TestRetrievalEvaluationOnSample(t *testing.T) {
	segments, err := parseTranscript(sampleTranscript)
	if err != nil {
		t.Fatal(err)
	}
	options := chunkOptions{TargetTokens: 120, MaxTokens: 200, OverlapTokens: 30, MinSegments: 1}
	chunks := buildChunks(segments, options)
	byID := segmentMap(segments)
	index := newBM25(textTokens(chunksText(chunks, byID)))

	cases := []struct {
		Question string
		Gold     []string
	}{
		{"手机端怎么接收分享", []string{"s2"}},
		{"没有字幕时怎么做语音识别", []string{"s3"}},
		{"长视频为什么要分段", []string{"s4"}},
		{"字幕时间戳有什么用", []string{"s5"}},
		{"后续追问怎么找依据", []string{"s6"}},
		{"任务状态为什么要保存", []string{"s7"}},
		{"第一版先完成什么", []string{"s8"}},
		{"流程包括哪些步骤", []string{"s1"}},
	}
	recalled := 0
	for _, item := range cases {
		hits := index.Search(tokenize(item.Question), 5)
		hit := false
		for _, candidate := range hits {
			if candidate.Chunk < 0 || candidate.Chunk >= len(chunks) {
				continue
			}
			for _, id := range chunks[candidate.Chunk].SegmentIDs {
				for _, gold := range item.Gold {
					if id == gold {
						hit = true
					}
				}
			}
		}
		if hit {
			recalled++
		} else {
			t.Logf("未召回: %s (gold=%v)", item.Question, item.Gold)
		}
	}
	recall := float64(recalled) / float64(len(cases))
	t.Logf("sample retrieval recall@5 = %.2f (%d/%d), chunks=%d", recall, recalled, len(cases), len(chunks))
	if recall < 0.75 {
		t.Fatalf("recall@5 过低: %.2f", recall)
	}
	if !strings.Contains(strings.Join(chunksText(chunks, byID), " "), "时间戳") {
		t.Fatal("分块文本不应丢失原字幕内容")
	}
}
