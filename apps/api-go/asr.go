package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const maxServiceResponseBytes = 4 * 1024 * 1024

var manifestPattern = regexp.MustCompile(`^("([^"]|"")*"|[^,]+),([0-9.]+),([0-9.]+)$`)

type AudioChunk struct {
	File   string
	Offset float64
}

type segmentDraft struct {
	Text  string
	Start *float64
	End   *float64
}

type serviceError struct {
	Message string
}

func (e *serviceError) Error() string { return e.Message }

// AudioTranscriber splits audio with FFmpeg and sends each chunk to an OpenAI-compatible endpoint.
type AudioTranscriber struct {
	SplitAudio func(input, directory string, seconds float64) ([]AudioChunk, error)
	Fetch      func(request *http.Request) (*http.Response, error)
}

func (t *AudioTranscriber) Enabled() bool {
	return strings.TrimSpace(os.Getenv("ASR_API_KEY")) != ""
}

func numberSetting(name string, fallback, minimum, maximum float64) (float64, error) {
	text := strings.TrimSpace(os.Getenv(name))
	value := fallback
	if text != "" {
		parsed, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return 0, fmt.Errorf("%s 配置超出支持范围", name)
		}
		value = parsed
	}
	if value < minimum || value > maximum {
		return 0, fmt.Errorf("%s 配置超出支持范围", name)
	}
	return value, nil
}

func inside(parent, child string) bool {
	difference, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return difference != "" && difference != "." && difference != ".." &&
		!strings.HasPrefix(difference, ".."+string(os.PathSeparator)) && !filepath.IsAbs(difference)
}

// parseManifest uses FFmpeg's segment list so real split boundaries survive codec rounding.
func parseManifest(csv, directory string) ([]AudioChunk, error) {
	chunks := make([]AudioChunk, 0)
	for _, line := range strings.Split(strings.TrimSpace(csv), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		match := manifestPattern.FindStringSubmatch(line)
		if match == nil {
			return nil, errors.New("音频分段清单格式不正确")
		}
		name := match[1]
		if strings.HasPrefix(name, `"`) && strings.HasSuffix(name, `"`) && len(name) >= 2 {
			name = strings.ReplaceAll(name[1:len(name)-1], `""`, `"`)
		}
		file, err := filepath.Abs(filepath.Join(directory, name))
		if err != nil {
			return nil, errors.New("音频分段清单无效")
		}
		offset, err := strconv.ParseFloat(match[3], 64)
		if err != nil || offset < 0 || !inside(directory, file) {
			return nil, errors.New("音频分段清单无效")
		}
		chunks = append(chunks, AudioChunk{File: file, Offset: offset})
	}
	return chunks, nil
}

func splitAudio(input, directory string, seconds float64) ([]AudioChunk, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, ffmpegPath(),
		"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-i", input,
		"-map", "0:a:0", "-vn", "-ac", "1", "-ar", "16000", "-c:a", "libmp3lame", "-b:a", "64k",
		"-f", "segment", "-segment_time", strconv.FormatFloat(seconds, 'f', -1, 64), "-reset_timestamps", "1",
		"-segment_list", "chunks.csv", "-segment_list_type", "csv", "part-%05d.mp3",
	)
	command.Dir = directory
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return nil, errors.New("未找到 FFmpeg，请检查 FFMPEG_PATH 或安装项目工具")
		}
		if ctx.Err() == context.DeadlineExceeded {
			return nil, errors.New("音频切片超时，请缩短视频或检查音频文件")
		}
		return nil, errors.New("音频处理失败，请确认视频包含可解码的音轨")
	}
	data, err := os.ReadFile(filepath.Join(directory, "chunks.csv"))
	if err != nil {
		return nil, errors.New("音频分段清单格式不正确")
	}
	return parseManifest(string(data), directory)
}

func readServiceJSON(response *http.Response) (any, error) {
	if response.Body == nil {
		return nil, &serviceError{Message: "语音服务返回了空响应"}
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxServiceResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, &serviceError{Message: "语音服务返回了空响应"}
	}
	if len(data) > maxServiceResponseBytes {
		return nil, &serviceError{Message: "语音服务响应过大，请缩短单次转写时长"}
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, &serviceError{Message: "语音服务未返回有效 JSON，请检查 ASR_RESPONSE_FORMAT"}
	}
	return value, nil
}

func resultSegments(value any, offset float64) ([]segmentDraft, error) {
	object, ok := value.(map[string]any)
	if !ok {
		return nil, &serviceError{Message: "语音服务返回格式不正确"}
	}
	if raw, ok := object["segments"].([]any); ok && len(raw) > 0 {
		drafts := make([]segmentDraft, 0, len(raw))
		for _, item := range raw {
			segment, ok := item.(map[string]any)
			if !ok {
				return nil, &serviceError{Message: "语音服务返回了无效的字幕片段"}
			}
			text, ok := segment["text"].(string)
			if !ok {
				return nil, &serviceError{Message: "语音服务返回的字幕缺少文本"}
			}
			text = strings.TrimSpace(text)
			if text == "" {
				continue
			}
			start, startOK := segment["start"].(float64)
			startValid := startOK && start >= 0
			end, endOK := segment["end"].(float64)
			endValid := startValid && endOK && end >= start
			draft := segmentDraft{Text: text}
			if startValid {
				draft.Start = ptr(start + offset)
			}
			if endValid {
				draft.End = ptr(end + offset)
			}
			drafts = append(drafts, draft)
		}
		if len(drafts) > 0 {
			return drafts, nil
		}
	}
	if text, ok := object["text"].(string); ok && strings.TrimSpace(text) != "" {
		return []segmentDraft{{Text: strings.TrimSpace(text)}}, nil
	}
	// An empty response must not advance a task with invented or missing content.
	return nil, &serviceError{Message: "语音服务未识别到有效文本；请确认音轨中存在可辨识的人声"}
}

func (t *AudioTranscriber) Transcribe(file string, onProgress func(message string) error) ([]Segment, string, error) {
	apiKey := strings.TrimSpace(os.Getenv("ASR_API_KEY"))
	if apiKey == "" {
		return nil, "", errors.New("视频没有可用字幕，需要配置后端 ASR_API_KEY 才能将音轨转为字幕")
	}
	model := strings.TrimSpace(os.Getenv("ASR_MODEL"))
	if model == "" {
		model = "whisper-1"
	}
	format := strings.TrimSpace(os.Getenv("ASR_RESPONSE_FORMAT"))
	if format == "" {
		format = "verbose_json"
	}
	if format != "verbose_json" && format != "json" {
		return nil, "", errors.New("ASR_RESPONSE_FORMAT 只支持 verbose_json 或 json")
	}
	base := strings.TrimSpace(os.Getenv("ASR_BASE_URL"))
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	base = strings.TrimRight(base, "/")
	qwenMode := useQwenASR(model, base)
	endpointPath := "/audio/transcriptions"
	if qwenMode {
		endpointPath = "/chat/completions"
	}
	endpoint, err := url.Parse(base + endpointPath)
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.User != nil ||
		endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return nil, "", errors.New("ASR_BASE_URL 必须是有效的 HTTP 或 HTTPS 服务基础地址")
	}
	chunkSeconds, err := numberSetting("ASR_CHUNK_SECONDS", 300, 30, 1800)
	if err != nil {
		return nil, "", err
	}
	maxUploadMB, err := numberSetting("ASR_MAX_UPLOAD_MB", 20, 1, 25)
	if err != nil {
		return nil, "", err
	}
	maxBytes := int64(maxUploadMB * 1024 * 1024)
	timeoutMS, err := numberSetting("ASR_TIMEOUT_MS", 120000, 1000, 600000)
	if err != nil {
		return nil, "", err
	}

	input, err := filepath.Abs(file)
	if err != nil {
		return nil, "", errors.New("音轨文件为空或不可读取")
	}
	info, err := os.Stat(input)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return nil, "", errors.New("音轨文件为空或不可读取")
	}
	parent := filepath.Dir(input)
	scratch, err := os.MkdirTemp(parent, ".asr-")
	if err != nil {
		return nil, "", errors.New("无法创建音频处理目录")
	}
	defer func() {
		// MkdirTemp supplied the exact absolute target; never remove the source audio or parent.
		if inside(parent, scratch) && strings.HasPrefix(filepath.Base(scratch), ".asr-") {
			os.RemoveAll(scratch)
		}
	}()

	if err := onProgress("正在压缩音轨并切分语音片段"); err != nil {
		return nil, "", err
	}
	splitter := t.SplitAudio
	if splitter == nil {
		splitter = splitAudio
	}
	chunks, err := splitter(input, scratch, chunkSeconds)
	if err != nil {
		return nil, "", err
	}
	if len(chunks) == 0 || len(chunks) > 1000 {
		return nil, "", errors.New("音轨分段数量无效或视频过长")
	}
	output := make([]Segment, 0)
	previousOffset := -1.0
	for index, chunk := range chunks {
		if !inside(scratch, chunk.File) || chunk.Offset < 0 || chunk.Offset < previousOffset {
			return nil, "", errors.New("音轨分段位置无效")
		}
		previousOffset = chunk.Offset
		chunkInfo, err := os.Stat(chunk.File)
		if err != nil || !chunkInfo.Mode().IsRegular() || chunkInfo.Size() == 0 {
			return nil, "", errors.New("音轨分段为空")
		}
		if chunkInfo.Size() > maxBytes {
			return nil, "", errors.New("音轨分段超过上传限制，请调小 ASR_CHUNK_SECONDS")
		}
		if err := onProgress(fmt.Sprintf("正在将音轨转为字幕（%d/%d）", index+1, len(chunks))); err != nil {
			return nil, "", err
		}
		var value any
		if qwenMode {
			value, err = t.transcribeQwenChunk(endpoint.String(), apiKey, model, chunk, time.Duration(timeoutMS)*time.Millisecond)
		} else {
			value, err = t.transcribeChunk(endpoint.String(), apiKey, model, format, chunk, time.Duration(timeoutMS)*time.Millisecond)
		}
		if err != nil {
			return nil, "", err
		}
		drafts, err := resultSegments(value, chunk.Offset)
		if err != nil {
			return nil, "", err
		}
		for _, draft := range drafts {
			output = append(output, Segment{ID: fmt.Sprintf("s%d", len(output)+1), Start: draft.Start, End: draft.End, Text: draft.Text})
		}
	}
	timestampSource := "asr"
	for _, segment := range output {
		if segment.Start == nil {
			timestampSource = "unavailable"
			break
		}
	}
	return output, timestampSource, nil
}

func useQwenASR(model, base string) bool {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("ASR_MODE")))
	if mode == "qwen" {
		return true
	}
	if mode == "openai" {
		return false
	}
	lowerBase := strings.ToLower(base)
	return strings.Contains(strings.ToLower(model), "qwen") &&
		(strings.Contains(lowerBase, "maas.aliyuncs.com") || strings.Contains(lowerBase, "dashscope"))
}

func qwenLanguage(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if strings.HasPrefix(value, "zh") {
		return "zh"
	}
	return value
}

func (t *AudioTranscriber) transcribeQwenChunk(endpoint, apiKey, model string, chunk AudioChunk, timeout time.Duration) (any, error) {
	data, err := os.ReadFile(chunk.File)
	if err != nil {
		return nil, errors.New("音轨分段为空")
	}
	dataURI := "data:audio/mpeg;base64," + base64.StdEncoding.EncodeToString(data)
	if len(dataURI) > 10*1024*1024 {
		return nil, errors.New("音轨分段超过 Qwen ASR 的 10MB 输入限制，请调小 ASR_CHUNK_SECONDS")
	}
	payload := map[string]any{
		"model": model,
		"messages": []any{map[string]any{
			"role": "user",
			"content": []any{map[string]any{
				"type":        "input_audio",
				"input_audio": map[string]any{"data": dataURI},
			}},
		}},
		"stream": false,
	}
	if language := qwenLanguage(os.Getenv("ASR_LANGUAGE")); language != "" {
		payload["asr_options"] = map[string]any{"language": language, "enable_itn": false}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, errors.New("语音请求构造失败")
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("语音服务连接失败或超时，请检查网络和 ASR 配置")
	}
	request.Header.Set("Authorization", "Bearer "+apiKey)
	request.Header.Set("Content-Type", "application/json")
	fetch := t.Fetch
	if fetch == nil {
		fetch = func(request *http.Request) (*http.Response, error) {
			return http.DefaultClient.Do(request)
		}
	}
	response, err := fetch(request)
	if err != nil {
		return nil, errors.New("语音服务连接失败或超时，请检查网络和 ASR 配置")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return nil, &serviceError{Message: fmt.Sprintf("语音服务返回 HTTP %d，请检查 ASR 服务地址、密钥、模型或格式配置", response.StatusCode)}
	}
	value, err := readServiceJSON(response)
	if err != nil {
		return nil, err
	}
	text, err := qwenResultText(value)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text}, nil
}

func qwenResultText(value any) (string, error) {
	object, ok := value.(map[string]any)
	if !ok {
		return "", &serviceError{Message: "语音服务返回格式不正确"}
	}
	choices, ok := object["choices"].([]any)
	if !ok || len(choices) == 0 {
		return "", &serviceError{Message: "语音服务未返回识别结果"}
	}
	choice, ok := choices[0].(map[string]any)
	if !ok {
		return "", &serviceError{Message: "语音服务未返回识别结果"}
	}
	message, ok := choice["message"].(map[string]any)
	if !ok {
		return "", &serviceError{Message: "语音服务未返回识别结果"}
	}
	switch content := message["content"].(type) {
	case string:
		if strings.TrimSpace(content) == "" {
			return "", &serviceError{Message: "语音服务未识别到有效文本"}
		}
		return strings.TrimSpace(content), nil
	case []any:
		parts := make([]string, 0, len(content))
		for _, item := range content {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if text, ok := entry["text"].(string); ok && strings.TrimSpace(text) != "" {
				parts = append(parts, strings.TrimSpace(text))
			}
		}
		if len(parts) == 0 {
			return "", &serviceError{Message: "语音服务未识别到有效文本"}
		}
		return strings.Join(parts, ""), nil
	default:
		return "", &serviceError{Message: "语音服务返回格式不正确"}
	}
}

func (t *AudioTranscriber) transcribeChunk(endpoint, apiKey, model, format string, chunk AudioChunk, timeout time.Duration) (any, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	filename := strings.ReplaceAll(filepath.Base(chunk.File), `"`, "")
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, filename))
	header.Set("Content-Type", "audio/mpeg")
	part, err := writer.CreatePart(header)
	if err != nil {
		return nil, errors.New("音频处理失败，请确认视频包含可解码的音轨")
	}
	data, err := os.ReadFile(chunk.File)
	if err != nil {
		return nil, errors.New("音轨分段为空")
	}
	if _, err := part.Write(data); err != nil {
		return nil, errors.New("音频处理失败，请确认视频包含可解码的音轨")
	}
	if err := writer.WriteField("model", model); err != nil {
		return nil, errors.New("音频处理失败，请确认视频包含可解码的音轨")
	}
	if err := writer.WriteField("response_format", format); err != nil {
		return nil, errors.New("音频处理失败，请确认视频包含可解码的音轨")
	}
	if format == "verbose_json" {
		if err := writer.WriteField("timestamp_granularities[]", "segment"); err != nil {
			return nil, errors.New("音频处理失败，请确认视频包含可解码的音轨")
		}
	}
	if language := strings.TrimSpace(os.Getenv("ASR_LANGUAGE")); language != "" {
		if err := writer.WriteField("language", language); err != nil {
			return nil, errors.New("音频处理失败，请确认视频包含可解码的音轨")
		}
	}
	if err := writer.Close(); err != nil {
		return nil, errors.New("音频处理失败，请确认视频包含可解码的音轨")
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body.Bytes()))
	if err != nil {
		return nil, errors.New("语音服务连接失败或超时，请检查网络和 ASR 配置")
	}
	request.Header.Set("Authorization", "Bearer "+apiKey)
	request.Header.Set("Content-Type", writer.FormDataContentType())

	fetch := t.Fetch
	if fetch == nil {
		fetch = func(request *http.Request) (*http.Response, error) {
			return http.DefaultClient.Do(request)
		}
	}
	response, err := fetch(request)
	if err != nil {
		return nil, errors.New("语音服务连接失败或超时，请检查网络和 ASR 配置")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		// Do not forward provider response text, which may echo credentials or user content.
		return nil, &serviceError{Message: fmt.Sprintf("语音服务返回 HTTP %d，请检查 ASR 服务地址、密钥、模型或格式配置", response.StatusCode)}
	}
	value, err := readServiceJSON(response)
	if err != nil {
		var serviceFailure *serviceError
		if errors.As(err, &serviceFailure) {
			return nil, err
		}
		return nil, errors.New("语音服务连接失败或超时，请检查网络和 ASR 配置")
	}
	return value, nil
}
