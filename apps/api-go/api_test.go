package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type testClient struct {
	t    *testing.T
	base string
}

func (c testClient) do(method, path string, body []byte) (int, []byte) {
	c.t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequest(method, c.base+path, reader)
	if err != nil {
		c.t.Fatalf("构造请求失败: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		c.t.Fatalf("请求失败: %v", err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		c.t.Fatalf("读取响应失败: %v", err)
	}
	return response.StatusCode, data
}

func (c testClient) get(path string) (int, []byte) { return c.do(http.MethodGet, path, nil) }

func (c testClient) post(path string, body any) (int, []byte) {
	c.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		c.t.Fatalf("序列化请求失败: %v", err)
	}
	return c.do(http.MethodPost, path, data)
}

func (c testClient) task(id string) map[string]any {
	c.t.Helper()
	status, data := c.get("/tasks/" + id)
	if status != http.StatusOK {
		c.t.Fatalf("读取任务失败: %d %s", status, data)
	}
	var task map[string]any
	if err := json.Unmarshal(data, &task); err != nil {
		c.t.Fatalf("任务 JSON 无效: %v", err)
	}
	return task
}

func (c testClient) completed(id string) map[string]any {
	c.t.Helper()
	for index := 0; index < 200; index++ {
		task := c.task(id)
		status, _ := task["status"].(string)
		if status == "completed" || status == "failed" || status == "awaiting_transcript" {
			return task
		}
		time.Sleep(20 * time.Millisecond)
	}
	c.t.Fatalf("任务未在测试期限内结束")
	return nil
}

func disableAI(t *testing.T) {
	t.Helper()
	t.Setenv("LLM_API_KEY", "")
	t.Setenv("LLM_MODEL", "")
	t.Setenv("ASR_API_KEY", "")
	// Keep the unit suite on the local file/BM25 path; integration runs use Docker.
	t.Setenv("DATABASE_URL", "")
	t.Setenv("ELASTICSEARCH_URL", "")
}

func newTestApp(t *testing.T, media AcquireFunc) (*App, *httptest.Server) {
	t.Helper()
	disableAI(t)
	t.Setenv("DATA_DIR", t.TempDir())
	app, err := NewApp(media)
	if err != nil {
		t.Fatalf("启动测试服务失败: %v", err)
	}
	server := httptest.NewServer(app.Handler())
	t.Cleanup(func() {
		server.Close()
		app.Close()
	})
	return app, server
}

func fakeMedia(recoverLink *atomic.Bool) AcquireFunc {
	return func(url string, progress func(message string, percent int) error) (AcquiredContent, error) {
		if err := progress("正在读取测试字幕", 12); err != nil {
			return AcquiredContent{}, err
		}
		switch {
		case strings.Contains(url, "subtitle-demo") || (strings.Contains(url, "retry-demo") && recoverLink.Load()):
			return AcquiredContent{
				Title:            "从平台读取的真实标题",
				Segments:         []Segment{{ID: "s1", Start: ptr(3.0), End: ptr(8.0), Text: "直接取得平台字幕，无需手动粘贴。"}},
				TranscriptSource: "platform",
				TimestampSource:  "platform",
				SubtitleLanguage: "zh",
			}, nil
		case strings.Contains(url, "audio-demo"):
			return AcquiredContent{
				Title:            "无字幕的视频",
				Segments:         []Segment{{ID: "s1", Text: "这段内容来自音轨识别。"}},
				TranscriptSource: "asr",
				TimestampSource:  "unavailable",
			}, nil
		default:
			return AcquiredContent{}, errors.New("测试模拟：暂时无法获取平台内容")
		}
	}
}

func TestHealthReportsOfflineModelMode(t *testing.T) {
	_, server := newTestApp(t, fakeMedia(&atomic.Bool{}))
	client := testClient{t: t, base: server.URL}
	status, data := client.get("/health")
	if status != http.StatusOK {
		t.Fatalf("health 状态码 = %d", status)
	}
	var health map[string]any
	if err := json.Unmarshal(data, &health); err != nil {
		t.Fatal(err)
	}
	if health["aiEnabled"] != false {
		t.Fatalf("aiEnabled = %v", health["aiEnabled"])
	}
}

func TestSampleRunsQueueExtractionAndGroundedQuestion(t *testing.T) {
	_, server := newTestApp(t, fakeMedia(&atomic.Bool{}))
	client := testClient{t: t, base: server.URL}
	status, data := client.post("/tasks", map[string]any{"source": "sample"})
	if status != http.StatusCreated {
		t.Fatalf("创建样例任务状态码 = %d %s", status, data)
	}
	var created map[string]any
	if err := json.Unmarshal(data, &created); err != nil {
		t.Fatal(err)
	}
	task := client.completed(created["id"].(string))
	if task["status"] != "completed" || task["platform"] != "sample" {
		t.Fatalf("任务状态异常: %v", task)
	}
	summary := task["summary"].(map[string]any)
	if summary["mode"] != "extractive" {
		t.Fatalf("摘要模式 = %v", summary["mode"])
	}
	ids := map[string]struct{}{}
	for _, rawChapter := range summary["chapters"].([]any) {
		chapter := rawChapter.(map[string]any)
		for _, rawID := range chapter["evidenceIds"].([]any) {
			ids[rawID.(string)] = struct{}{}
		}
	}
	if len(ids) != int(task["segmentCount"].(float64)) {
		t.Fatalf("章节没有覆盖全部片段: %d/%v", len(ids), task["segmentCount"])
	}
	firstChapter := summary["chapters"].([]any)[0].(map[string]any)
	if firstChapter["start"] != float64(0) {
		t.Fatalf("首章开始时间 = %v", firstChapter["start"])
	}
	if _, ok := task["segments"]; ok {
		t.Fatal("任务响应不应暴露完整字幕数组")
	}
	status, data = client.post("/tasks/"+created["id"].(string)+"/questions", map[string]any{"question": "字幕时间戳"})
	if status != http.StatusCreated {
		t.Fatalf("提问状态码 = %d %s", status, data)
	}
	var answer map[string]any
	if err := json.Unmarshal(data, &answer); err != nil {
		t.Fatal(err)
	}
	grounded := false
	for _, rawSegment := range answer["evidence"].([]any) {
		if strings.Contains(rawSegment.(map[string]any)["text"].(string), "时间戳") {
			grounded = true
		}
	}
	if !grounded {
		t.Fatal("回答没有附带包含关键词的来源片段")
	}
}

func TestFailedAcquisitionAcceptsManualTranscript(t *testing.T) {
	_, server := newTestApp(t, fakeMedia(&atomic.Bool{}))
	client := testClient{t: t, base: server.URL}
	status, data := client.post("/tasks", map[string]any{"source": "link", "url": "分享一个视频 https://youtu.be/abcdefg1234"})
	if status != http.StatusCreated {
		t.Fatalf("创建链接任务状态码 = %d %s", status, data)
	}
	var created map[string]any
	if err := json.Unmarshal(data, &created); err != nil {
		t.Fatal(err)
	}
	if created["status"] != "queued" && created["status"] != "processing" {
		t.Fatalf("初始状态 = %v", created["status"])
	}
	if _, ok := created["summary"]; ok {
		t.Fatal("尚未处理的任务不应有摘要")
	}
	id := created["id"].(string)
	if task := client.completed(id); task["status"] != "awaiting_transcript" {
		t.Fatalf("状态 = %v", task["status"])
	}
	if status, _ := client.post("/tasks/"+id+"/questions", map[string]any{"question": "讲了什么"}); status != http.StatusBadRequest {
		t.Fatalf("未完成任务提问状态码 = %d", status)
	}
	status, data = client.post("/tasks/"+id+"/transcript", map[string]any{"transcript": "[00:05] 真实导入的字幕。\n[00:35] 后半段的独立结论。"})
	if status != http.StatusCreated {
		t.Fatalf("补充字幕状态码 = %d %s", status, data)
	}
	task := client.completed(id)
	if int(task["segmentCount"].(float64)) != 2 {
		t.Fatalf("片段数 = %v", task["segmentCount"])
	}
	firstChapter := task["summary"].(map[string]any)["chapters"].([]any)[0].(map[string]any)
	if firstChapter["start"] != float64(5) {
		t.Fatalf("首章开始时间 = %v", firstChapter["start"])
	}
}

func TestSubtitleLinkCompletesAutomatically(t *testing.T) {
	_, server := newTestApp(t, fakeMedia(&atomic.Bool{}))
	client := testClient{t: t, base: server.URL}
	status, data := client.post("/tasks", map[string]any{"source": "link", "url": "https://youtu.be/subtitle-demo"})
	if status != http.StatusCreated {
		t.Fatalf("状态码 = %d %s", status, data)
	}
	var created map[string]any
	if err := json.Unmarshal(data, &created); err != nil {
		t.Fatal(err)
	}
	task := client.completed(created["id"].(string))
	if task["status"] != "completed" {
		t.Fatalf("状态 = %v", task["status"])
	}
	if task["title"] != "从平台读取的真实标题" || task["transcriptSource"] != "platform" || task["subtitleLanguage"] != "zh" {
		t.Fatalf("来源信息不正确: %v", task)
	}
	firstChapter := task["summary"].(map[string]any)["chapters"].([]any)[0].(map[string]any)
	if firstChapter["start"] != float64(3) {
		t.Fatalf("首章开始时间 = %v", firstChapter["start"])
	}
}

func TestAudioTranscriptionFeedsSameSummaryPipeline(t *testing.T) {
	_, server := newTestApp(t, fakeMedia(&atomic.Bool{}))
	client := testClient{t: t, base: server.URL}
	status, data := client.post("/tasks", map[string]any{"source": "link", "url": "https://youtu.be/audio-demo"})
	if status != http.StatusCreated {
		t.Fatalf("状态码 = %d %s", status, data)
	}
	var created map[string]any
	if err := json.Unmarshal(data, &created); err != nil {
		t.Fatal(err)
	}
	task := client.completed(created["id"].(string))
	if task["status"] != "completed" || task["transcriptSource"] != "asr" || task["hasTimestamps"] != false {
		t.Fatalf("任务信息不正确: %v", task)
	}
	firstChapter := task["summary"].(map[string]any)["chapters"].([]any)[0].(map[string]any)
	if firstChapter["start"] != nil {
		t.Fatalf("无时间戳时不应估算开始时间: %v", firstChapter["start"])
	}
}

func TestQuestionStreamEmitsDeltasAndDone(t *testing.T) {
	_, server := newTestApp(t, fakeMedia(&atomic.Bool{}))
	client := testClient{t: t, base: server.URL}
	status, data := client.post("/tasks", map[string]any{"source": "sample"})
	if status != http.StatusCreated {
		t.Fatalf("创建样例任务状态码 = %d", status)
	}
	var created map[string]any
	if err := json.Unmarshal(data, &created); err != nil {
		t.Fatal(err)
	}
	id := created["id"].(string)
	client.completed(id)
	status, body := client.post("/tasks/"+id+"/questions/stream", map[string]any{"question": "字幕时间戳有什么用"})
	if status != http.StatusOK {
		t.Fatalf("流式提问状态码 = %d", status)
	}
	text := string(body)
	if !strings.Contains(text, "event: delta") || !strings.Contains(text, "event: done") {
		t.Fatalf("缺少流式事件: %s", text)
	}
}

func TestQuestionConversationIsRetained(t *testing.T) {
	_, server := newTestApp(t, fakeMedia(&atomic.Bool{}))
	client := testClient{t: t, base: server.URL}
	status, data := client.post("/tasks", map[string]any{"source": "sample"})
	if status != http.StatusCreated {
		t.Fatalf("创建样例任务状态码 = %d", status)
	}
	var created map[string]any
	if err := json.Unmarshal(data, &created); err != nil {
		t.Fatal(err)
	}
	id := created["id"].(string)
	client.completed(id)
	if status, _ := client.post("/tasks/"+id+"/questions", map[string]any{"question": "字幕时间戳有什么用"}); status != http.StatusCreated {
		t.Fatalf("提问状态码 = %d", status)
	}
	status, data = client.get("/tasks/" + id + "/messages")
	if status != http.StatusOK {
		t.Fatalf("读取问答记录状态码 = %d %s", status, data)
	}
	var messages []map[string]any
	if err := json.Unmarshal(data, &messages); err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 || messages[0]["role"] != "user" || messages[1]["role"] != "assistant" {
		t.Fatalf("问答记录不完整: %+v", messages)
	}
	if _, ok := messages[1]["answer"]; !ok {
		t.Fatalf("助手消息缺少 answer: %+v", messages[1])
	}
}

func TestResummarizeExistingNote(t *testing.T) {
	_, server := newTestApp(t, fakeMedia(&atomic.Bool{}))
	client := testClient{t: t, base: server.URL}
	status, data := client.post("/tasks", map[string]any{"source": "sample"})
	if status != http.StatusCreated {
		t.Fatalf("创建样例任务状态码 = %d", status)
	}
	var created map[string]any
	if err := json.Unmarshal(data, &created); err != nil {
		t.Fatal(err)
	}
	id := created["id"].(string)
	client.completed(id)
	status, data = client.post("/tasks/"+id+"/resummarize", map[string]any{})
	if status != http.StatusCreated {
		t.Fatalf("重新整理状态码 = %d %s", status, data)
	}
	task := client.completed(id)
	if task["status"] != "completed" || task["summary"] == nil {
		t.Fatalf("重新整理后任务不完整: %+v", task)
	}
}

func TestRetryAfterPlatformRecovers(t *testing.T) {
	recoverLink := &atomic.Bool{}
	_, server := newTestApp(t, fakeMedia(recoverLink))
	client := testClient{t: t, base: server.URL}
	status, data := client.post("/tasks", map[string]any{"source": "link", "url": "https://youtu.be/retry-demo"})
	if status != http.StatusCreated {
		t.Fatalf("状态码 = %d %s", status, data)
	}
	var created map[string]any
	if err := json.Unmarshal(data, &created); err != nil {
		t.Fatal(err)
	}
	id := created["id"].(string)
	if task := client.completed(id); task["status"] != "awaiting_transcript" {
		t.Fatalf("状态 = %v", task["status"])
	}
	recoverLink.Store(true)
	if status, _ := client.post("/tasks/"+id+"/retry", map[string]any{}); status != http.StatusCreated {
		t.Fatalf("重试状态码 = %d", status)
	}
	if task := client.completed(id); task["status"] != "completed" {
		t.Fatalf("重试后状态 = %v", task["status"])
	}
	if status, _ := client.post("/tasks/"+id+"/retry", map[string]any{}); status != http.StatusBadRequest {
		t.Fatalf("已完成任务重试状态码 = %d", status)
	}
}

func TestPlainTextKeepsUnknownTimestamps(t *testing.T) {
	_, server := newTestApp(t, fakeMedia(&atomic.Bool{}))
	client := testClient{t: t, base: server.URL}
	status, data := client.post("/tasks", map[string]any{"source": "manual", "transcript": "这一段只介绍火星观测。\n后一段介绍望远镜。"})
	if status != http.StatusCreated {
		t.Fatalf("状态码 = %d %s", status, data)
	}
	var created map[string]any
	if err := json.Unmarshal(data, &created); err != nil {
		t.Fatal(err)
	}
	task := client.completed(created["id"].(string))
	if task["hasTimestamps"] != false {
		t.Fatalf("hasTimestamps = %v", task["hasTimestamps"])
	}
	for _, rawChapter := range task["summary"].(map[string]any)["chapters"].([]any) {
		if rawChapter.(map[string]any)["start"] != nil {
			t.Fatalf("纯文本不应生成时间戳: %v", rawChapter)
		}
	}
	status, data = client.post("/tasks/"+created["id"].(string)+"/questions", map[string]any{"question": "香蕉蛋糕配方"})
	if status != http.StatusCreated {
		t.Fatalf("状态码 = %d %s", status, data)
	}
	var answer map[string]any
	if err := json.Unmarshal(data, &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer["evidence"].([]any)) != 0 {
		t.Fatalf("不应凭空匹配证据: %v", answer["evidence"])
	}
	if text, _ := answer["text"].(string); !strings.Contains(text, "没有匹配") {
		t.Fatalf("提示语 = %q", text)
	}
}

func TestRejectsInvalidInput(t *testing.T) {
	_, server := newTestApp(t, fakeMedia(&atomic.Bool{}))
	client := testClient{t: t, base: server.URL}
	cases := []map[string]any{
		{"source": "manual", "transcript": " "},
		{"source": "manual", "transcript": strings.Repeat("字", 60001)},
		{"source": "link", "url": "https://youtube.com.evil.test/watch?v=123"},
		{"source": "link", "url": "http://127.0.0.1/admin"},
		{"source": "unsupported"},
	}
	for _, body := range cases {
		if status, data := client.post("/tasks", body); status != http.StatusBadRequest {
			t.Fatalf("输入 %v 状态码 = %d %s", body, status, data)
		}
	}
	if status, _ := client.get("/tasks/does-not-exist"); status != http.StatusNotFound {
		t.Fatalf("未知任务状态码 = %d", status)
	}
}

func TestParseTranscriptSupportsCommonFormats(t *testing.T) {
	srt, err := parseTranscript("1\n00:01:02,300 --> 00:01:05,000\n第一句\n\n2\n00:02:00,000 --> 00:02:05,000\n第二句")
	if err != nil {
		t.Fatal(err)
	}
	if srt[0].Start == nil || *srt[0].Start != 62.3 || srt[1].Start == nil || *srt[1].Start != 120 {
		t.Fatalf("SRT 时间解析错误: %+v", srt)
	}
	vtt, err := parseTranscript("WEBVTT\n\n00:05.000 --> 00:08.000\n<b>字幕</b>")
	if err != nil {
		t.Fatal(err)
	}
	if vtt[0].Text != "字幕" {
		t.Fatalf("VTT 文本 = %q", vtt[0].Text)
	}
	numeric, err := parseTranscript("2026")
	if err != nil || numeric[0].Text != "2026" {
		t.Fatalf("纯数字文本被误判: %+v %v", numeric, err)
	}
	note, err := parseTranscript("WEBVTT\n\nNOTE 内部备注\n不要作为字幕\n\ncue-a\n00:05.000 --> 00:08.000\n真实字幕")
	if err != nil || note[0].Text != "真实字幕" {
		t.Fatalf("NOTE 块被误读: %+v %v", note, err)
	}
	if _, err := parseTranscript("[00:99] 错误时间"); err == nil {
		t.Fatal("无效时间应报错")
	}
	long := strings.Repeat("甲", 1500) + "尾部证据"
	pieces, err := parseTranscript(long)
	if err != nil {
		t.Fatal(err)
	}
	var joined strings.Builder
	for _, piece := range pieces {
		joined.WriteString(piece.Text)
	}
	if joined.String() != long {
		t.Fatal("长文本尾部丢失")
	}
	if _, err := parseTranscript("1\n00:05.000 --> 00:01.000\n错误"); err == nil {
		t.Fatal("结束时间早于开始时间应报错")
	}
	source, err := identifyVideo("https://b23.tv/demo")
	if err != nil || source.Platform != "bilibili" {
		t.Fatalf("平台识别错误: %+v %v", source, err)
	}
}

func TestRestartKeepsResults(t *testing.T) {
	disableAI(t)
	t.Setenv("DATA_DIR", t.TempDir())
	app, err := NewApp(fakeMedia(&atomic.Bool{}))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(app.Handler())
	client := testClient{t: t, base: server.URL}
	status, data := client.post("/tasks", map[string]any{"source": "link", "url": "https://www.bilibili.com/video/BV1demo"})
	if status != http.StatusCreated {
		t.Fatalf("状态码 = %d %s", status, data)
	}
	var created map[string]any
	if err := json.Unmarshal(data, &created); err != nil {
		t.Fatal(err)
	}
	id := created["id"].(string)
	if task := client.completed(id); task["status"] != "awaiting_transcript" {
		t.Fatalf("状态 = %v", task["status"])
	}
	sampleStatus, sampleData := client.post("/tasks", map[string]any{"source": "sample"})
	if sampleStatus != http.StatusCreated {
		t.Fatalf("创建样例任务状态码 = %d %s", sampleStatus, sampleData)
	}
	var sample map[string]any
	if err := json.Unmarshal(sampleData, &sample); err != nil {
		t.Fatal(err)
	}
	if task := client.completed(sample["id"].(string)); task["status"] != "completed" {
		t.Fatalf("样例任务状态 = %v", task["status"])
	}
	server.Close()
	app.Close()

	app2, err := NewApp(fakeMedia(&atomic.Bool{}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app2.Close)
	server2 := httptest.NewServer(app2.Handler())
	t.Cleanup(server2.Close)
	client2 := testClient{t: t, base: server2.URL}
	if task := client2.task(id); task["status"] != "awaiting_transcript" {
		t.Fatalf("重启后状态 = %v", task["status"])
	}
	status, data = client2.get("/tasks")
	if status != http.StatusOK {
		t.Fatalf("任务列表状态码 = %d", status)
	}
	var tasks []map[string]any
	if err := json.Unmarshal(data, &tasks); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, task := range tasks {
		if task["status"] == "completed" {
			found = true
		}
	}
	if !found {
		t.Fatal("重启后没有保留历史完成结果")
	}
}

func TestChatRetriesNonJSONResponse(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<html>upstream bad gateway</html>")
			return
		}
		content, _ := json.Marshal(map[string]any{"ok": true})
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": string(content)}}}})
	}))
	defer server.Close()
	disableAI(t)
	t.Setenv("LLM_API_KEY", "test-not-a-real-key")
	t.Setenv("LLM_MODEL", "test-model")
	t.Setenv("LLM_BASE_URL", server.URL)
	value, err := (&Intelligence{}).chat("system", "input")
	if err != nil {
		t.Fatalf("非 JSON 响应应重试成功: %v", err)
	}
	result, ok := value.(map[string]any)
	if !ok || result["ok"] != true || calls.Load() != 2 {
		t.Fatalf("重试结果不正确: %+v calls=%d", value, calls.Load())
	}
}

func TestAISummaryCoversTailAndRejectsUnknownReferences(t *testing.T) {
	var calls atomic.Int32
	var invalid atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Errorf("模型请求无效: %v", err)
			return
		}
		var data []map[string]any
		if err := json.Unmarshal([]byte(input.Messages[1].Content), &data); err != nil {
			t.Errorf("消息内容无效: %v", err)
			return
		}
		calls.Add(1)
		ids := make([]string, 0)
		for _, item := range data {
			if id, ok := item["id"].(string); ok {
				ids = append(ids, id)
				continue
			}
			for _, rawChapter := range item["chapters"].([]any) {
				for _, rawID := range rawChapter.(map[string]any)["evidenceIds"].([]any) {
					ids = append(ids, rawID.(string))
				}
			}
		}
		if invalid.Load() {
			ids = []string{"nonexistent"}
		}
		content := map[string]any{
			"overview":   "覆盖所有输入",
			"highlights": []any{map[string]any{"text": "有依据的要点", "evidenceIds": ids}},
			"chapters":   []any{map[string]any{"title": "章节", "summary": "包括末段", "evidenceIds": ids}},
		}
		encoded, _ := json.Marshal(content)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": string(encoded)}}}})
	}))
	defer server.Close()
	disableAI(t)
	t.Setenv("LLM_API_KEY", "test-not-a-real-key")
	t.Setenv("LLM_MODEL", "test-model")
	t.Setenv("LLM_BASE_URL", server.URL+"/v1")

	segments := make([]Segment, 0, 16)
	for index := 0; index < 16; index++ {
		segments = append(segments, Segment{ID: fmt.Sprintf("s%d", index), Start: ptr(float64(index) * 60), Text: strings.Repeat("测试内容", 150)})
	}
	summary, err := (&Intelligence{}).Summarize(segments, func(done, total int) error { return nil }, false)
	if err != nil {
		t.Fatalf("摘要失败: %v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("模型调用次数 = %d", calls.Load())
	}
	if summary.Mode != "ai" {
		t.Fatalf("摘要模式 = %s", summary.Mode)
	}
	hasTail := false
	for _, id := range summary.Chapters[0].EvidenceIDs {
		if id == "s15" {
			hasTail = true
		}
	}
	if !hasTail {
		t.Fatalf("合并摘要没有覆盖末段: %v", summary.Chapters[0].EvidenceIDs)
	}
	invalid.Store(true)
	if _, err := (&Intelligence{}).Summarize(segments[:1], func(done, total int) error { return nil }, false); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("应拒绝不存在的引用，实际: %v", err)
	}
}

func TestParseSummaryToleratesNullOptionalFields(t *testing.T) {
	value := map[string]any{
		"tldr":       nil,
		"overview":   "概述",
		"chapters":   []any{map[string]any{"title": "章节", "summary": "说明", "points": nil, "evidenceIds": nil}},
		"keyTerms":   nil,
		"highlights": []any{map[string]any{"text": "观点", "evidenceIds": nil}},
	}
	parsed, err := parseSummary(value)
	if err != nil {
		t.Fatalf("可选字段为 null 时不应失败: %v", err)
	}
	if len(parsed.Chapters) != 1 || len(parsed.Highlights) != 1 || len(parsed.KeyTerms) != 0 {
		t.Fatalf("可选字段解析不正确: %+v", parsed)
	}
}

func TestMergeSummaryPartsFallback(t *testing.T) {
	parts := []aiSummary{
		{TLDR: "总览", Overview: "第一段", Highlights: []aiHighlight{{Text: "A"}}, Chapters: []aiChapter{{Title: "主题", Summary: "x"}}},
		{Overview: "第二段", Highlights: []aiHighlight{{Text: "A"}, {Text: "B"}}, Chapters: []aiChapter{{Title: "主题", Summary: "y"}}, KeyTerms: []aiKeyTerm{{Term: "术语", Definition: "定义"}}},
	}
	merged := mergeSummaryParts(parts)
	if merged.TLDR != "总览" || merged.Overview != "第一段 第二段" {
		t.Fatalf("合并概述不正确: %+v", merged)
	}
	if len(merged.Highlights) != 2 || len(merged.Chapters) != 1 || len(merged.KeyTerms) != 1 {
		t.Fatalf("合并去重不正确: %+v", merged)
	}
}

func TestParseSummaryStructuredFields(t *testing.T) {
	value := map[string]any{
		"tldr":     "一句话结论",
		"overview": "主题与核心论点",
		"chapters": []any{map[string]any{
			"title": "第一章", "summary": "章节说明", "points": []any{"要点一", "要点二"}, "evidenceIds": []any{"s1"},
		}},
		"keyTerms":   []any{map[string]any{"term": "对冲", "definition": "锁定价格风险", "evidenceIds": []any{"s1"}}},
		"highlights": []any{map[string]any{"text": "完整观点", "evidenceIds": []any{"s1"}}},
	}
	parsed, err := parseSummary(value)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.TLDR != "一句话结论" || len(parsed.KeyTerms) != 1 || parsed.KeyTerms[0].Term != "对冲" {
		t.Fatalf("结构化字段丢失: %+v", parsed)
	}
	if len(parsed.Chapters[0].Points) != 2 {
		t.Fatalf("章节要点丢失: %+v", parsed.Chapters[0])
	}
}

func TestSummaryHasNoUpperLimits(t *testing.T) {
	ids := func(count int) []any {
		values := make([]any, 0, count)
		for index := 0; index < count; index++ {
			values = append(values, fmt.Sprintf("s%d", index+1))
		}
		return values
	}
	highlights := make([]any, 0, 30)
	for index := 0; index < 30; index++ {
		highlights = append(highlights, map[string]any{"text": strings.Repeat("要点", 2000), "evidenceIds": ids(35)})
	}
	chapters := make([]any, 0, 40)
	for index := 0; index < 40; index++ {
		chapters = append(chapters, map[string]any{"title": strings.Repeat("章节标题", 50), "summary": strings.Repeat("章节正文", 2000), "evidenceIds": ids(120)})
	}
	overview := strings.Repeat("概述", 4000)
	parsed, err := parseSummary(map[string]any{"overview": overview, "highlights": highlights, "chapters": chapters})
	if err != nil {
		t.Fatalf("不应再受数量/长度上限限制: %v", err)
	}
	if len(parsed.Highlights) != 30 || len(parsed.Chapters) != 40 {
		t.Fatalf("条目数被截断: %d/%d", len(parsed.Highlights), len(parsed.Chapters))
	}
	if runeLength(parsed.Overview) != runeLength(overview) {
		t.Fatalf("概述被截断: %d/%d", runeLength(parsed.Overview), runeLength(overview))
	}
	if len(parsed.Highlights[0].EvidenceIDs) != 35 || len(parsed.Chapters[0].EvidenceIDs) != 120 {
		t.Fatalf("引用数量被截断: %d/%d", len(parsed.Highlights[0].EvidenceIDs), len(parsed.Chapters[0].EvidenceIDs))
	}
}

func TestCandidatesAreOrderedByLanguagePreference(t *testing.T) {
	metadata := VideoMetadata{
		Subtitles: orderedTracks{
			Keys: []string{"en", "zh", "live_chat", "unsupported"},
			Values: map[string][]SubtitleTrack{
				"en":          {{Ext: "vtt"}},
				"zh":          {{Ext: "srt"}},
				"live_chat":   {{Ext: "json3"}},
				"unsupported": {{Ext: "ass"}},
			},
		},
		AutomaticCaptions: orderedTracks{
			Keys:   []string{"zh"},
			Values: map[string][]SubtitleTrack{"zh": {{Ext: "vtt"}}},
		},
	}
	got := subtitleCandidates(metadata, []string{"zh", "en"})
	want := []subtitleCandidate{{Automatic: false, Language: "zh"}, {Automatic: false, Language: "en"}, {Automatic: true, Language: "zh"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("候选顺序 = %+v，期望 %+v", got, want)
	}
}

func TestParsePlatformSubtitleMergesRollingCaptions(t *testing.T) {
	segments, err := parsePlatformSubtitle("WEBVTT\nKind: captions\nLanguage: en\n\n00:00.000 --> 00:01.500\nhello &amp; world\n\n00:01.490 --> 00:03.000\nhello &amp; world\n\n00:04.000 --> 00:05.000\nhello &amp; world", "vtt")
	if err != nil {
		t.Fatal(err)
	}
	if len(segments) != 2 || segments[0].Text != "hello & world" || segments[0].End == nil || *segments[0].End != 3 {
		t.Fatalf("滚动字幕合并错误: %+v", segments)
	}
	json3 := `{"events":[{"tStartMs":1500,"dDurationMs":2000,"segs":[{"utf8":"平台"},{"utf8":"字幕"}]}]}`
	parsed, err := parsePlatformSubtitle(json3, "json3")
	if err != nil || parsed[0].Start == nil || *parsed[0].Start != 1.5 || parsed[0].Text != "平台字幕" {
		t.Fatalf("json3 解析错误: %+v %v", parsed, err)
	}
}
