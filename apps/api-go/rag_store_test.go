package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVideoIdentityIsStableAcrossShareURLs(t *testing.T) {
	short := &StoredTask{Task: Task{Platform: "youtube", URL: stringPtr("https://youtu.be/8qAHj1a0H4c?si=share"), Title: "期货"}, Source: "link"}
	watch := &StoredTask{Task: Task{Platform: "youtube", URL: stringPtr("https://www.youtube.com/watch?v=8qAHj1a0H4c&t=30&utm_source=x"), Title: "期货"}, Source: "link"}
	first := videoIdentityForTask(short)
	second := videoIdentityForTask(watch)
	if first.ID != "youtube:8qAHj1a0H4c" || second.ID != first.ID {
		t.Fatalf("同一视频的链接没有归一化: %q / %q", first.ID, second.ID)
	}
	if first.ExternalID != "8qAHj1a0H4c" {
		t.Fatalf("external id = %q", first.ExternalID)
	}
}

func TestCanonicalSubtitleFile(t *testing.T) {
	directory := t.TempDir()
	task := &StoredTask{
		Task: Task{
			ID: "task-1", Platform: "youtube", Title: "测试视频",
			URL: stringPtr("https://youtu.be/abc123"), TranscriptSource: stringPtr("platform"),
		},
		Source: "link",
		Segments: []Segment{
			{ID: "s1", Start: ptr(0.0), End: ptr(2.0), Text: "第一句"},
			{ID: "s2", Start: ptr(62.0), Text: "第二句"},
		},
	}
	video := videoIdentityForTask(task)
	markdown := canonicalSubtitleMarkdown(task, video)
	if !strings.Contains(markdown, `video_id: "youtube:abc123"`) || !strings.Contains(markdown, "[00:01:02] 第二句") {
		t.Fatalf("字幕 Markdown 格式不正确:\n%s", markdown)
	}
	path, size, err := saveSubtitleFile(directory, video.ID, markdown)
	if err != nil {
		t.Fatal(err)
	}
	if size != int64(len(markdown)) {
		t.Fatalf("文件大小 = %d", size)
	}
	if !strings.Contains(path, subtitleSHA256(markdown)[:16]) {
		t.Fatalf("路径没有包含内容 hash: %s", path)
	}
	data, err := os.ReadFile(filepath.Join(directory, path))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != markdown {
		t.Fatal("字幕文件内容不一致")
	}
}

func TestVideoFingerprintTracksMetadata(t *testing.T) {
	metadata := VideoMetadata{
		Title: "期货", Duration: ptr(600.0), UploadDate: "20260101",
		Subtitles: orderedTracks{Keys: []string{"zh", "en"}},
	}
	first := fingerprintFromMetadata(metadata)
	second := fingerprintFromMetadata(metadata)
	if first.Signature != second.Signature {
		t.Fatal("相同元数据的签名应稳定")
	}
	metadata.Title = "期货（修订版）"
	changed := fingerprintFromMetadata(metadata)
	if changed.Signature == first.Signature {
		t.Fatal("标题变化应产生新签名")
	}
	metadata.Title = "期货"
	metadata.Duration = ptr(601.0)
	if fingerprintFromMetadata(metadata).Signature == first.Signature {
		t.Fatal("时长变化应产生新签名")
	}
}

func TestBilibiliShareURLNormalization(t *testing.T) {
	raw := "https://www.bilibili.com/video/BV1h69vBnERp/%EF%BC%9Fshare_source=copy_web&vd_source=abc"
	source, err := identifyVideo(raw)
	if err != nil {
		t.Fatal(err)
	}
	if source.Platform != "bilibili" || source.URL != "https://www.bilibili.com/video/BV1h69vBnERp" {
		t.Fatalf("B站分享链接归一化 = %+v", source)
	}
	fullWidth := "https://www.bilibili.com/video/BV1h69vBnERp/？share_source=copy_web&vd_source=abc"
	normalized := normalizeVideoURL(fullWidth)
	if normalized != "https://www.bilibili.com/video/BV1h69vBnERp" {
		t.Fatalf("全角问号归一化 = %q", normalized)
	}
}

func TestNormalizeVideoURL(t *testing.T) {
	normalized := normalizeVideoURL("https://www.youtube.com/watch?v=abc&t=30&si=x&utm_source=z#frag")
	if normalized != "https://www.youtube.com/watch?v=abc" {
		t.Fatalf("URL 归一化 = %q", normalized)
	}
}
