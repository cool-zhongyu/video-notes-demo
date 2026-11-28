package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeTranscriber struct {
	fn func(file string) ([]Segment, string, error)
}

func (f fakeTranscriber) Transcribe(file string, onProgress func(message string) error) ([]Segment, string, error) {
	return f.fn(file)
}

func noProgress(string, int) error { return nil }

func containsArgument(args []string, wanted string) bool {
	for _, argument := range args {
		if argument == wanted {
			return true
		}
	}
	return false
}

func TestSubtitleDownloadSkipsAudioAndCleansUp(t *testing.T) {
	var directory string
	var metadataArgs []string
	acquirer := &MediaAcquirer{
		AsrEnabled:  func() bool { return false },
		Transcriber: fakeTranscriber{fn: func(string) ([]Segment, string, error) { t.Fatal("不应进行转写"); return nil, "", nil }},
		Run: func(args []string, working string) (string, error) {
			directory = working
			if containsArgument(args, "--dump-single-json") {
				metadataArgs = args
				return `{"title":"有字幕视频","subtitles":{"zh":[{"ext":"vtt"}]},"formats":[{"acodec":"aac"}]}`, nil
			}
			if !containsArgument(args, "--skip-download") {
				t.Errorf("缺少 --skip-download: %v", args)
			}
			if err := os.WriteFile(filepath.Join(working, "subtitle.zh.vtt"), []byte("WEBVTT\n\n00:00.000 --> 00:02.000\n这是真实平台字幕"), 0o644); err != nil {
				t.Errorf("写入字幕失败: %v", err)
			}
			return "", nil
		},
	}
	result, err := acquirer.Acquire("https://www.bilibili.com/video/BV1example", noProgress)
	if err != nil {
		t.Fatalf("获取字幕失败: %v", err)
	}
	if result.TranscriptSource != "platform" || result.Title != "有字幕视频" {
		t.Fatalf("结果不正确: %+v", result)
	}
	for _, flag := range []string{"--write-subs", "--write-auto-subs", "--simulate"} {
		if !containsArgument(metadataArgs, flag) {
			t.Fatalf("元信息命令缺少 %s: %v", flag, metadataArgs)
		}
	}
	if _, err := os.Stat(directory); !os.IsNotExist(err) {
		t.Fatalf("工作目录没有清理: %v", err)
	}
}

func TestBrokenSubtitleFallsBackToAudio(t *testing.T) {
	downloads := 0
	transcriptions := 0
	var directory string
	acquirer := &MediaAcquirer{
		AsrEnabled: func() bool { return true },
		Transcriber: fakeTranscriber{fn: func(file string) ([]Segment, string, error) {
			if _, err := os.Stat(file); err != nil {
				t.Errorf("音轨文件不可读: %v", err)
			}
			transcriptions++
			return []Segment{{ID: "s1", Text: "来自音频的字幕"}}, "unavailable", nil
		}},
		Run: func(args []string, working string) (string, error) {
			directory = working
			if containsArgument(args, "--dump-single-json") {
				return `{"automatic_captions":{"zh":[{"ext":"json3"}]},"formats":[{"acodec":"aac"}]}`, nil
			}
			if containsArgument(args, "--skip-download") {
				if err := os.WriteFile(filepath.Join(working, "subtitle.zh.json3"), []byte("{}"), 0o644); err != nil {
					t.Errorf("写入损坏字幕失败: %v", err)
				}
				return "", nil
			}
			downloads++
			if err := os.WriteFile(filepath.Join(working, "audio.m4a"), []byte("audio"), 0o644); err != nil {
				t.Errorf("写入音轨失败: %v", err)
			}
			return "", nil
		},
	}
	result, err := acquirer.Acquire("https://youtu.be/example", noProgress)
	if err != nil {
		t.Fatalf("获取音轨失败: %v", err)
	}
	if result.TranscriptSource != "asr" || result.TimestampSource != "unavailable" {
		t.Fatalf("来源信息不正确: %+v", result)
	}
	if downloads != 1 || transcriptions != 1 {
		t.Fatalf("下载 %d 次，转写 %d 次", downloads, transcriptions)
	}
	if _, err := os.Stat(directory); !os.IsNotExist(err) {
		t.Fatalf("工作目录没有清理: %v", err)
	}
}

func TestMissingASRKeyStopsBeforeDownload(t *testing.T) {
	calls := 0
	acquirer := &MediaAcquirer{
		AsrEnabled:  func() bool { return false },
		Transcriber: fakeTranscriber{fn: func(string) ([]Segment, string, error) { t.Fatal("不应转写"); return nil, "", nil }},
		Run: func(args []string, working string) (string, error) {
			calls++
			return `{"formats":[{"acodec":"aac"}]}`, nil
		},
	}
	if _, err := acquirer.Acquire("https://youtu.be/example", noProgress); err == nil || !strings.Contains(err.Error(), "ASR_API_KEY") {
		t.Fatalf("应提示配置 ASR_API_KEY，实际: %v", err)
	}
	if calls != 1 {
		t.Fatalf("调用次数 = %d", calls)
	}
}

func TestLiveOrSilentVideoFails(t *testing.T) {
	for _, metadata := range []string{`{"formats":[{"acodec":"none"}]}`, `{"is_live":true}`} {
		acquirer := &MediaAcquirer{
			AsrEnabled:  func() bool { return true },
			Transcriber: fakeTranscriber{fn: func(string) ([]Segment, string, error) { t.Fatal("不应转写"); return nil, "", nil }},
			Run: func(args []string, working string) (string, error) {
				return metadata, nil
			},
		}
		_, err := acquirer.Acquire("https://youtu.be/example", noProgress)
		if err == nil || (!strings.Contains(err.Error(), "音轨") && !strings.Contains(err.Error(), "直播")) {
			t.Fatalf("元数据 %s 应明确失败，实际: %v", metadata, err)
		}
	}
}

func TestRejectsInternalAndLookalikeHosts(t *testing.T) {
	acquirer := &MediaAcquirer{
		AsrEnabled:  func() bool { return true },
		Transcriber: fakeTranscriber{fn: func(string) ([]Segment, string, error) { t.Fatal("不应转写"); return nil, "", nil }},
		Run:         func(args []string, working string) (string, error) { t.Fatal("不应启动下载器"); return "", nil },
	}
	if _, err := acquirer.Acquire("http://127.0.0.1/file", noProgress); err == nil {
		t.Fatal("应拒绝内网地址")
	}
	if _, err := acquirer.Acquire("https://bilibili.com.evil.test/file", noProgress); err == nil {
		t.Fatal("应拒绝仿冒域名")
	}
}
