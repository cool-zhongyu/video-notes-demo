package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
)

type capturedRequest struct {
	Path   string
	Header http.Header
	Body   string
}

type asrTestServer struct {
	server   *httptest.Server
	mu       sync.Mutex
	requests []capturedRequest
	respond  func(number int, w http.ResponseWriter)
}

func newASRTestServer(t *testing.T) *asrTestServer {
	t.Helper()
	helper := &asrTestServer{respond: func(number int, w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"text":"已识别的文本。"}`)
	}}
	helper.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		helper.mu.Lock()
		helper.requests = append(helper.requests, capturedRequest{Path: r.URL.Path, Header: r.Header.Clone(), Body: string(body)})
		number := len(helper.requests)
		respond := helper.respond
		helper.mu.Unlock()
		respond(number, w)
	}))
	t.Cleanup(helper.server.Close)
	return helper
}

func (s *asrTestServer) setRespond(respond func(number int, w http.ResponseWriter)) {
	s.mu.Lock()
	s.respond = respond
	s.mu.Unlock()
}

func (s *asrTestServer) captured() []capturedRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	copied := make([]capturedRequest, len(s.requests))
	copy(copied, s.requests)
	return copied
}

// configureASR points the transcriber at the local fake service and clears optional settings.
func configureASR(t *testing.T, server *asrTestServer) {
	t.Helper()
	for _, name := range []string{"ASR_LANGUAGE", "ASR_CHUNK_SECONDS", "ASR_MAX_UPLOAD_MB", "ASR_RESPONSE_FORMAT", "ASR_TIMEOUT_MS", "FFMPEG_PATH"} {
		t.Setenv(name, "")
	}
	t.Setenv("ASR_API_KEY", "test-only-not-a-real-secret")
	t.Setenv("ASR_BASE_URL", server.server.URL+"/v1")
	t.Setenv("ASR_MODEL", "test-whisper")
}

func newASRFixture(t *testing.T) (string, string) {
	t.Helper()
	directory := t.TempDir()
	input := filepath.Join(directory, "source.audio")
	if err := os.WriteFile(input, []byte("original audio file"), 0o644); err != nil {
		t.Fatal(err)
	}
	return directory, input
}

func report(string) error { return nil }

func chunkSplitter(t *testing.T, offsets []float64, bytes int) func(input, directory string, seconds float64) ([]AudioChunk, error) {
	t.Helper()
	return func(input, directory string, seconds float64) ([]AudioChunk, error) {
		chunks := make([]AudioChunk, 0, len(offsets))
		for index, offset := range offsets {
			file := filepath.Join(directory, fmt.Sprintf("part-%d.mp3", index))
			if err := os.WriteFile(file, make([]byte, bytes), 0o644); err != nil {
				return nil, err
			}
			chunks = append(chunks, AudioChunk{File: file, Offset: offset})
		}
		return chunks, nil
	}
}

func assertClean(t *testing.T, directory, input string) {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if !reflect.DeepEqual(names, []string{"source.audio"}) {
		t.Fatalf("临时文件未清理: %v", names)
	}
	data, err := os.ReadFile(input)
	if err != nil || string(data) != "original audio file" {
		t.Fatalf("源音轨被修改: %q %v", data, err)
	}
}

func bundledFFmpeg(t *testing.T) string {
	t.Helper()
	name := "ffmpeg"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(projectRoot(), "node_modules", "ffmpeg-static", name)
	if _, err := os.Stat(path); err != nil {
		t.Skip("未找到 ffmpeg-static，跳过真实 FFmpeg 测试")
	}
	return path
}

func TestNoASRKeyStopsBeforePaidRequest(t *testing.T) {
	server := newASRTestServer(t)
	directory, input := newASRFixture(t)
	t.Setenv("ASR_API_KEY", "")
	called := false
	transcriber := &AudioTranscriber{SplitAudio: func(input, directory string, seconds float64) ([]AudioChunk, error) {
		called = true
		return nil, nil
	}}
	if transcriber.Enabled() {
		t.Fatal("空密钥不应视为已启用")
	}
	if _, _, err := transcriber.Transcribe(input, report); err == nil || !strings.Contains(err.Error(), "ASR_API_KEY") {
		t.Fatalf("应提示缺少 ASR_API_KEY，实际: %v", err)
	}
	if called {
		t.Fatal("没有密钥时不应切分音频")
	}
	if len(server.captured()) != 0 {
		t.Fatal("没有密钥时不应发出请求")
	}
	assertClean(t, directory, input)
}

func TestRealFFmpegSplitsAudioAndPostsMultipart(t *testing.T) {
	server := newASRTestServer(t)
	configureASR(t, server)
	directory, input := newASRFixture(t)
	binary := bundledFFmpeg(t)
	t.Setenv("FFMPEG_PATH", binary)
	wav := filepath.Join(directory, "sine.wav")
	if output, err := exec.Command(binary, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=1", "-y", wav).CombinedOutput(); err != nil {
		t.Fatalf("生成测试音频失败: %v %s", err, output)
	}
	segments, timestampSource, err := (&AudioTranscriber{}).Transcribe(wav, report)
	if err != nil {
		t.Fatalf("转写失败: %v", err)
	}
	if len(segments) != 1 || timestampSource != "unavailable" {
		t.Fatalf("结果不正确: %+v %s", segments, timestampSource)
	}
	requests := server.captured()
	if len(requests) != 1 {
		t.Fatalf("请求次数 = %d", len(requests))
	}
	if !strings.Contains(requests[0].Header.Get("Content-Type"), "multipart/form-data") {
		t.Fatalf("Content-Type = %q", requests[0].Header.Get("Content-Type"))
	}
	os.Remove(wav)
	assertClean(t, directory, input)
}

func TestChunkedMultipartKeepsRealOffsetsAndCleansUp(t *testing.T) {
	server := newASRTestServer(t)
	configureASR(t, server)
	server.setRespond(func(number int, w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"segments":[{"start":0.5,"end":1.25,"text":"第 %d 段文本"}]}`, number)
	})
	t.Setenv("ASR_LANGUAGE", "zh")
	directory, input := newASRFixture(t)
	progress := make([]string, 0)
	transcriber := &AudioTranscriber{SplitAudio: chunkSplitter(t, []float64{0, 300.024}, 10)}
	segments, timestampSource, err := transcriber.Transcribe(input, func(message string) error {
		progress = append(progress, message)
		return nil
	})
	if err != nil {
		t.Fatalf("转写失败: %v", err)
	}
	if timestampSource != "asr" {
		t.Fatalf("时间戳来源 = %s", timestampSource)
	}
	if len(segments) != 2 || segments[0].ID != "s1" || segments[1].ID != "s2" {
		t.Fatalf("片段编号错误: %+v", segments)
	}
	if segments[0].Start == nil || *segments[0].Start != 0.5 {
		t.Fatalf("首段开始时间 = %v", segments[0].Start)
	}
	if segments[1].Start == nil || *segments[1].Start != 300.524 || segments[1].End == nil || *segments[1].End != 301.274 {
		t.Fatalf("第二段时间 = %v-%v", segments[1].Start, segments[1].End)
	}
	requests := server.captured()
	if len(requests) != 2 {
		t.Fatalf("请求次数 = %d", len(requests))
	}
	if requests[0].Path != "/v1/audio/transcriptions" {
		t.Fatalf("请求路径 = %s", requests[0].Path)
	}
	if authorization := requests[0].Header.Get("Authorization"); authorization != "Bearer test-only-not-a-real-secret" {
		t.Fatalf("Authorization = %q", authorization)
	}
	if !strings.Contains(requests[0].Header.Get("Content-Type"), "multipart/form-data; boundary=") {
		t.Fatalf("Content-Type = %q", requests[0].Header.Get("Content-Type"))
	}
	for _, fragment := range []string{
		`name="file"; filename="part-0.mp3"`,
		"name=\"model\"\r\n\r\ntest-whisper",
		"name=\"response_format\"\r\n\r\nverbose_json",
		"name=\"language\"\r\n\r\nzh",
		`name="timestamp_granularities[]"`,
	} {
		if !strings.Contains(requests[0].Body, fragment) {
			t.Fatalf("multipart 缺少 %q", fragment)
		}
	}
	joined := strings.Join(progress, "|")
	if !strings.Contains(joined, "2/2") {
		t.Fatalf("进度消息 = %q", joined)
	}
	assertClean(t, directory, input)
}

func TestTextOnlyResponseKeepsUnknownTimestamps(t *testing.T) {
	server := newASRTestServer(t)
	configureASR(t, server)
	t.Setenv("ASR_RESPONSE_FORMAT", "json")
	directory, input := newASRFixture(t)
	transcriber := &AudioTranscriber{SplitAudio: chunkSplitter(t, []float64{0, 300.024}, 10)}
	segments, timestampSource, err := transcriber.Transcribe(input, report)
	if err != nil {
		t.Fatalf("转写失败: %v", err)
	}
	if timestampSource != "unavailable" || len(segments) != 2 {
		t.Fatalf("结果不正确: %+v %s", segments, timestampSource)
	}
	for _, segment := range segments {
		if segment.Start != nil || segment.End != nil {
			t.Fatalf("不应伪造时间戳: %+v", segment)
		}
	}
	if strings.Contains(server.captured()[0].Body, "timestamp_granularities") {
		t.Fatal("json 模式不应请求分段时间戳")
	}
	assertClean(t, directory, input)
}

func TestUploadSizeIsCheckedBeforeSending(t *testing.T) {
	server := newASRTestServer(t)
	configureASR(t, server)
	t.Setenv("ASR_MAX_UPLOAD_MB", "1")
	directory, input := newASRFixture(t)
	transcriber := &AudioTranscriber{SplitAudio: chunkSplitter(t, []float64{0}, 1024*1024+1)}
	if _, _, err := transcriber.Transcribe(input, report); err == nil || !strings.Contains(err.Error(), "超过上传限制") {
		t.Fatalf("应拒绝超大分片，实际: %v", err)
	}
	if len(server.captured()) != 0 {
		t.Fatal("超大分片不应发出请求")
	}
	assertClean(t, directory, input)
}

func TestFailureResponseDoesNotLeakProviderText(t *testing.T) {
	server := newASRTestServer(t)
	configureASR(t, server)
	server.setRespond(func(number int, w http.ResponseWriter) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, "provider-secret-that-must-never-be-forwarded")
	})
	directory, input := newASRFixture(t)
	transcriber := &AudioTranscriber{SplitAudio: chunkSplitter(t, []float64{0}, 10)}
	_, _, err := transcriber.Transcribe(input, report)
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("错误 = %v", err)
	}
	if strings.Contains(err.Error(), "provider-secret") || strings.Contains(err.Error(), "test-only-not-a-real-secret") {
		t.Fatalf("错误泄漏了服务原文或密钥: %v", err)
	}
	assertClean(t, directory, input)
}

func TestEmptyAndInvalidResponsesAreRejected(t *testing.T) {
	server := newASRTestServer(t)
	configureASR(t, server)
	directory, input := newASRFixture(t)
	transcriber := &AudioTranscriber{SplitAudio: chunkSplitter(t, []float64{0}, 10)}
	server.setRespond(func(number int, w http.ResponseWriter) {
		io.WriteString(w, `{"text":"  ","segments":[]}`)
	})
	if _, _, err := transcriber.Transcribe(input, report); err == nil || !strings.Contains(err.Error(), "未识别到有效文本") {
		t.Fatalf("空转写应报错，实际: %v", err)
	}
	assertClean(t, directory, input)
	server.setRespond(func(number int, w http.ResponseWriter) {
		io.WriteString(w, "not json")
	})
	if _, _, err := transcriber.Transcribe(input, report); err == nil || !strings.Contains(err.Error(), "有效 JSON") {
		t.Fatalf("无效 JSON 应报错，实际: %v", err)
	}
	assertClean(t, directory, input)
}

func TestChunkOutsideScratchIsRejected(t *testing.T) {
	server := newASRTestServer(t)
	configureASR(t, server)
	directory, input := newASRFixture(t)
	transcriber := &AudioTranscriber{SplitAudio: func(input, scratch string, seconds float64) ([]AudioChunk, error) {
		return []AudioChunk{{File: input, Offset: 0}}, nil
	}}
	if _, _, err := transcriber.Transcribe(input, report); err == nil || !strings.Contains(err.Error(), "分段位置无效") {
		t.Fatalf("应拒绝越界分片，实际: %v", err)
	}
	if len(server.captured()) != 0 {
		t.Fatal("无效分片不应发出请求")
	}
	assertClean(t, directory, input)
}

func TestMissingFFmpegGivesActionableError(t *testing.T) {
	server := newASRTestServer(t)
	configureASR(t, server)
	t.Setenv("FFMPEG_PATH", filepath.Join(t.TempDir(), "nonexistent-ffmpeg.exe"))
	directory, input := newASRFixture(t)
	if _, _, err := (&AudioTranscriber{}).Transcribe(input, report); err == nil || !strings.Contains(err.Error(), "未找到 FFmpeg") {
		t.Fatalf("错误 = %v", err)
	}
	if len(server.captured()) != 0 {
		t.Fatal("缺少 FFmpeg 时不应发出请求")
	}
	assertClean(t, directory, input)
}

func TestTimeoutReleasesTemporaryFiles(t *testing.T) {
	server := newASRTestServer(t)
	configureASR(t, server)
	t.Setenv("ASR_TIMEOUT_MS", "1000")
	directory, input := newASRFixture(t)
	transcriber := &AudioTranscriber{
		SplitAudio: chunkSplitter(t, []float64{0}, 10),
		Fetch: func(request *http.Request) (*http.Response, error) {
			<-request.Context().Done()
			return nil, request.Context().Err()
		},
	}
	if _, _, err := transcriber.Transcribe(input, report); err == nil || !strings.Contains(err.Error(), "连接失败或超时") {
		t.Fatalf("错误 = %v", err)
	}
	assertClean(t, directory, input)
}

func TestQwenResultText(t *testing.T) {
	value := map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": []any{map[string]any{"text": "第一段"}, map[string]any{"text": "第二段"}}}}}}
	text, err := qwenResultText(value)
	if err != nil || text != "第一段第二段" {
		t.Fatalf("Qwen ASR 结果解析 = %q, %v", text, err)
	}
	if !useQwenASR("qwen-audio-3.1-asr-flash", "https://ws.cn-beijing.maas.aliyuncs.com/compatible-mode/v1") {
		t.Fatal("Qwen ASR 应自动识别")
	}
}
