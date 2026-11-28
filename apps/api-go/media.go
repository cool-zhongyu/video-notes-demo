package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type SubtitleTrack struct {
	Ext string `json:"ext"`
	URL string `json:"url"`
}

// orderedTracks keeps yt-dlp's language ordering, which the ranking logic relies on.
type orderedTracks struct {
	Keys   []string
	Values map[string][]SubtitleTrack
}

func (o *orderedTracks) UnmarshalJSON(data []byte) error {
	if string(bytes.TrimSpace(data)) == "null" {
		o.Keys = nil
		o.Values = map[string][]SubtitleTrack{}
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if delimiter, ok := token.(json.Delim); !ok || delimiter != '{' {
		return errors.New("字幕轨道格式不正确")
	}
	o.Keys = nil
	o.Values = map[string][]SubtitleTrack{}
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return err
		}
		key, ok := keyToken.(string)
		if !ok {
			return errors.New("字幕轨道格式不正确")
		}
		var tracks []SubtitleTrack
		if err := decoder.Decode(&tracks); err != nil {
			return err
		}
		o.Keys = append(o.Keys, key)
		o.Values[key] = tracks
	}
	_, err = decoder.Token()
	return err
}

type videoFormat struct {
	ACodec *string `json:"acodec"`
	VCodec *string `json:"vcodec"`
}

type VideoMetadata struct {
	Title             string        `json:"title"`
	Duration          *float64      `json:"duration"`
	IsLive            *bool         `json:"is_live"`
	UploadDate        string        `json:"upload_date"`
	Timestamp         *float64      `json:"timestamp"`
	ReleaseTimestamp  *float64      `json:"release_timestamp"`
	Modified          *float64      `json:"modified"`
	PubDate           *float64      `json:"pubdate"`
	Subtitles         orderedTracks `json:"subtitles"`
	AutomaticCaptions orderedTracks `json:"automatic_captions"`
	Formats           []videoFormat `json:"formats"`
	ACodec            *string       `json:"acodec"`
}

type VideoFingerprint struct {
	Signature  string
	Title      string
	ModifiedAt string
	Duration   *float64
	IsLive     bool
}

func fingerprintFromMetadata(metadata VideoMetadata) VideoFingerprint {
	manual := append([]string(nil), metadata.Subtitles.Keys...)
	automatic := append([]string(nil), metadata.AutomaticCaptions.Keys...)
	sort.Strings(manual)
	sort.Strings(automatic)
	payload := struct {
		Title      string   `json:"title"`
		Duration   *float64 `json:"duration"`
		UploadDate string   `json:"upload_date"`
		Timestamp  *float64 `json:"timestamp"`
		Release    *float64 `json:"release_timestamp"`
		Modified   *float64 `json:"modified"`
		PubDate    *float64 `json:"pubdate"`
		Manual     []string `json:"manual"`
		Automatic  []string `json:"automatic"`
	}{
		Title: metadata.Title, Duration: metadata.Duration, UploadDate: metadata.UploadDate,
		Timestamp: metadata.Timestamp, Release: metadata.ReleaseTimestamp,
		Modified: metadata.Modified, PubDate: metadata.PubDate,
		Manual: manual, Automatic: automatic,
	}
	encoded, _ := json.Marshal(payload)
	sum := sha256.Sum256(encoded)
	modifiedAt := metadata.UploadDate
	if metadata.Modified != nil {
		modifiedAt = time.Unix(int64(*metadata.Modified), 0).UTC().Format(time.RFC3339)
	} else if metadata.ReleaseTimestamp != nil {
		modifiedAt = time.Unix(int64(*metadata.ReleaseTimestamp), 0).UTC().Format(time.RFC3339)
	} else if metadata.PubDate != nil {
		modifiedAt = time.Unix(int64(*metadata.PubDate), 0).UTC().Format(time.RFC3339)
	}
	return VideoFingerprint{
		Signature: hex.EncodeToString(sum[:]), Title: metadata.Title, ModifiedAt: modifiedAt,
		Duration: metadata.Duration, IsLive: metadata.IsLive != nil && *metadata.IsLive,
	}
}

// Metadata fetches only the platform metadata. It is used to decide whether the
// cached subtitle for a link is still current, without downloading subtitles or audio.
func (m *MediaAcquirer) Metadata(videoURL string) (VideoFingerprint, error) {
	source, err := identifyVideo(videoURL)
	if err != nil {
		return VideoFingerprint{}, err
	}
	directory, err := os.MkdirTemp("", "video-notes-meta-")
	if err != nil {
		return VideoFingerprint{}, errors.New("无法创建视频信息临时目录")
	}
	defer os.RemoveAll(directory)
	raw, err := m.runner()([]string{"--dump-single-json", "--skip-download", "--no-write-subs", "--no-write-auto-subs", "--", source.URL}, directory)
	if err != nil {
		return VideoFingerprint{}, err
	}
	var metadata VideoMetadata
	if err := json.Unmarshal([]byte(raw), &metadata); err != nil {
		return VideoFingerprint{}, errors.New("视频平台没有返回有效的视频信息")
	}
	return fingerprintFromMetadata(metadata), nil
}

type subtitleCandidate struct {
	Automatic bool
	Language  string
}

type Transcriber interface {
	Transcribe(file string, onProgress func(message string) error) ([]Segment, string, error)
}

type MediaAcquirer struct {
	Run         func(args []string, directory string) (string, error)
	Transcriber Transcriber
	AsrEnabled  func() bool
}

func NewMediaAcquirer() *MediaAcquirer {
	return &MediaAcquirer{
		Run:         runYtDlp,
		Transcriber: &AudioTranscriber{},
		AsrEnabled: func() bool {
			return strings.TrimSpace(os.Getenv("ASR_API_KEY")) != ""
		},
	}
}

func cleanText(text string) string {
	text = tagPattern.ReplaceAllString(text, "")
	replacements := [][2]string{
		{"&amp;", "&"}, {"&lt;", "<"}, {"&gt;", ">"}, {"&quot;", `"`}, {"&#39;", "'"}, {"&nbsp;", " "},
	}
	for _, replacement := range replacements {
		text = strings.ReplaceAll(text, replacement[0], replacement[1])
	}
	return strings.TrimSpace(text)
}

// parsePlatformSubtitle reads yt-dlp subtitle files (JSON3 is used by YouTube).
func parsePlatformSubtitle(raw, extension string) ([]Segment, error) {
	var segments []Segment
	if extension == "json3" {
		var data struct {
			Events []struct {
				TStartMs    *float64 `json:"tStartMs"`
				DDurationMs *float64 `json:"dDurationMs"`
				Segs        []struct {
					UTF8 string `json:"utf8"`
				} `json:"segs"`
			} `json:"events"`
		}
		if err := json.Unmarshal([]byte(raw), &data); err != nil {
			return nil, errors.New("平台字幕为空")
		}
		for _, event := range data.Events {
			var builder strings.Builder
			for _, part := range event.Segs {
				builder.WriteString(part.UTF8)
			}
			text := cleanText(builder.String())
			if text == "" {
				continue
			}
			var start, end *float64
			if event.TStartMs != nil {
				value := *event.TStartMs / 1000
				start = &value
				if event.DDurationMs != nil {
					endValue := value + *event.DDurationMs/1000
					end = &endValue
				}
			}
			segments = append(segments, Segment{Start: start, End: end, Text: text})
		}
	} else {
		parsed, err := parseTranscript(raw)
		if err != nil {
			return nil, err
		}
		for _, segment := range parsed {
			segment.Text = cleanText(segment.Text)
			segments = append(segments, segment)
		}
	}
	// YouTube rolling captions can repeat the last line in consecutive cues.
	result := make([]Segment, 0, len(segments))
	for _, segment := range segments {
		if segment.Text == "" || (segment.Start != nil && *segment.Start < 0) {
			continue
		}
		if len(result) > 0 {
			previous := &result[len(result)-1]
			if previous.Text == segment.Text && (sameStart(previous.Start, segment.Start) ||
				(previous.End != nil && segment.Start != nil && *segment.Start < *previous.End)) {
				if segment.End != nil {
					base := 0.0
					if previous.End != nil {
						base = *previous.End
					}
					if *segment.End > base {
						base = *segment.End
					}
					previous.End = &base
				}
				continue
			}
		}
		segment.ID = fmt.Sprintf("s%d", len(result)+1)
		result = append(result, segment)
	}
	if len(result) == 0 {
		return nil, errors.New("平台字幕为空")
	}
	return result, nil
}

func sameStart(a, b *float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func subtitleRank(language string, languages []string) int {
	for index, preferred := range languages {
		if strings.EqualFold(language, preferred) {
			return index
		}
	}
	family := strings.Split(language, "-")[0]
	for index, preferred := range languages {
		if family == strings.Split(preferred, "-")[0] {
			return len(languages) + index
		}
	}
	return len(languages) * 2
}

func subtitleCandidates(metadata VideoMetadata, languages []string) []subtitleCandidate {
	candidates := make([]subtitleCandidate, 0)
	appendTracks := func(automatic bool, tracks orderedTracks) {
		for _, language := range tracks.Keys {
			if language == "live_chat" {
				continue
			}
			supported := false
			for _, track := range tracks.Values[language] {
				if track.Ext == "vtt" || track.Ext == "srt" || track.Ext == "json3" {
					supported = true
					break
				}
			}
			if supported {
				candidates = append(candidates, subtitleCandidate{Automatic: automatic, Language: language})
			}
		}
	}
	appendTracks(false, metadata.Subtitles)
	appendTracks(true, metadata.AutomaticCaptions)
	sort.SliceStable(candidates, func(i, j int) bool {
		left, right := candidates[i], candidates[j]
		if left.Automatic != right.Automatic {
			return !left.Automatic
		}
		return subtitleRank(left.Language, languages) < subtitleRank(right.Language, languages)
	})
	if len(candidates) > 6 {
		candidates = candidates[:6]
	}
	return candidates
}

var audioFilePattern = regexp.MustCompile(`^audio\.[a-zA-Z0-9]+$`)
var subtitleFilePattern = regexp.MustCompile(`^subtitle\.(.*\.)?(vtt|srt|json3)$`)

func (m *MediaAcquirer) runner() func(args []string, directory string) (string, error) {
	if m.Run != nil {
		return m.Run
	}
	return runYtDlp
}

func (m *MediaAcquirer) transcriber() Transcriber {
	if m.Transcriber != nil {
		return m.Transcriber
	}
	return &AudioTranscriber{}
}

func (m *MediaAcquirer) asrReady() bool {
	if m.AsrEnabled != nil {
		return m.AsrEnabled()
	}
	return strings.TrimSpace(os.Getenv("ASR_API_KEY")) != ""
}

func (m *MediaAcquirer) Acquire(videoURL string, progress func(message string, percent int) error) (AcquiredContent, error) {
	// Validate even internal calls. Never accept arbitrary source/download URLs from clients.
	source, err := identifyVideo(videoURL)
	if err != nil {
		return AcquiredContent{}, err
	}
	directory, err := os.MkdirTemp("", "video-notes-media-")
	if err != nil {
		return AcquiredContent{}, errors.New("无法创建视频处理目录")
	}
	defer func() {
		// directory is created by MkdirTemp under this exact prefix, never derived from a URL.
		if strings.HasPrefix(directory, filepath.Join(os.TempDir(), "video-notes-media-")) {
			os.RemoveAll(directory)
		}
	}()
	run := m.runner()

	if err := progress("正在读取视频信息和字幕轨道", 5); err != nil {
		return AcquiredContent{}, err
	}
	rawMetadata, err := run([]string{"--dump-single-json", "--write-subs", "--write-auto-subs", "--simulate", "--", source.URL}, directory)
	if err != nil {
		return AcquiredContent{}, err
	}
	var metadata VideoMetadata
	if err := json.Unmarshal([]byte(rawMetadata), &metadata); err != nil {
		return AcquiredContent{}, errors.New("视频平台没有返回有效的视频信息")
	}
	if metadata.IsLive != nil && *metadata.IsLive {
		return AcquiredContent{}, errors.New("暂不支持正在直播的视频，请在直播结束后重试")
	}
	maxDuration := float64(envSeconds("MEDIA_MAX_DURATION_SECONDS", 21600))
	if metadata.Duration != nil && *metadata.Duration > maxDuration {
		return AcquiredContent{}, errors.New("视频超过配置的时长上限")
	}
	metadataPath := filepath.Join(directory, "source.info.json")
	if err := os.WriteFile(metadataPath, []byte(rawMetadata), 0o644); err != nil {
		return AcquiredContent{}, errors.New("无法保存视频信息")
	}

	languages := make([]string, 0)
	for _, language := range strings.Split(processEnv("YTDLP_SUBTITLE_LANGS", "zh-Hans,zh-CN,zh,zh-TW,en"), ",") {
		if trimmed := strings.TrimSpace(language); trimmed != "" {
			languages = append(languages, trimmed)
		}
	}

	for _, candidate := range subtitleCandidates(metadata, languages) {
		kind := "平台"
		if candidate.Automatic {
			kind = "平台自动"
		}
		if err := progress(fmt.Sprintf("正在读取%s字幕（%s）", kind, candidate.Language), 12); err != nil {
			return AcquiredContent{}, err
		}
		acquired, err := m.trySubtitle(run, directory, metadataPath, candidate, source.Platform)
		if err == nil {
			acquired.Title = metadata.Title
			return acquired, nil
		}
		// A broken subtitle track must not prevent trying other tracks or audio.
		cleanupSubtitles(directory)
	}

	if !hasAudio(metadata) {
		return AcquiredContent{}, errors.New("未找到可用字幕或音轨，可手动导入字幕后继续")
	}
	if !m.asrReady() {
		return AcquiredContent{}, errors.New("没有可用字幕，视频存在音轨；请在后端 .env 填写 ASR_API_KEY，重启后点击重试")
	}
	if err := progress("未取得可用字幕，正在获取音轨", 18); err != nil {
		return AcquiredContent{}, err
	}
	maxAudioMB := processEnv("MEDIA_MAX_AUDIO_MB", "200")
	audio, err := m.downloadAudio(run, source, metadataPath, directory, maxAudioMB)
	if err != nil {
		return AcquiredContent{}, err
	}
	audioPath := filepath.Join(directory, audio)
	audioInfo, err := os.Stat(audioPath)
	if err != nil {
		return AcquiredContent{}, errors.New("未能获取音轨，可能受到平台访问限制或文件大小限制")
	}
	limitMB, err := strconv.ParseFloat(maxAudioMB, 64)
	if err != nil || limitMB <= 0 {
		limitMB = 200
	}
	if audioInfo.Size() > int64(limitMB*1024*1024) {
		return AcquiredContent{}, errors.New("音轨文件超过大小上限")
	}
	segments, timestampSource, err := m.transcriber().Transcribe(audioPath, func(message string) error {
		return progress(message, 30)
	})
	if err != nil {
		return AcquiredContent{}, err
	}
	return AcquiredContent{
		Title:            metadata.Title,
		Segments:         segments,
		TranscriptSource: "asr",
		TimestampSource:  timestampSource,
	}, nil
}

func (m *MediaAcquirer) trySubtitle(run func([]string, string) (string, error), directory, metadataPath string, candidate subtitleCandidate, platform string) (AcquiredContent, error) {
	language := regexp.QuoteMeta(candidate.Language)
	args := []string{"--load-info-json", metadataPath, "--skip-download"}
	if candidate.Automatic {
		args = append(args, "--write-auto-subs", "--no-write-subs")
	} else {
		args = append(args, "--write-subs", "--no-write-auto-subs")
	}
	args = append(args, "--sub-langs", "^"+language+"$", "--sub-format", "vtt/srt/json3", "--output", "subtitle.%(ext)s")
	if platform == "bilibili" {
		args = appendBilibiliCookie(args)
	}
	if _, err := run(args, directory); err != nil {
		return AcquiredContent{}, err
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return AcquiredContent{}, err
	}
	name := ""
	for _, entry := range entries {
		if subtitleFilePattern.MatchString(entry.Name()) {
			name = entry.Name()
			break
		}
	}
	if name == "" {
		return AcquiredContent{}, errors.New("平台字幕为空")
	}
	path := filepath.Join(directory, name)
	info, err := os.Stat(path)
	if err != nil {
		return AcquiredContent{}, err
	}
	if info.Size() > 8*1024*1024 {
		return AcquiredContent{}, errors.New("字幕文件过大")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return AcquiredContent{}, err
	}
	extension := strings.TrimPrefix(filepath.Ext(name), ".")
	segments, err := parsePlatformSubtitle(string(data), extension)
	if err != nil {
		return AcquiredContent{}, err
	}
	acquired := AcquiredContent{
		Title:            "",
		Segments:         segments,
		TranscriptSource: "platform",
		SubtitleLanguage: candidate.Language,
		TimestampSource:  "unavailable",
	}
	if hasAnyTimestamp(segments) {
		acquired.TimestampSource = "platform"
	}
	return acquired, nil
}

func (m *MediaAcquirer) downloadAudio(run func([]string, string) (string, error), source VideoSource, metadataPath, directory, maxAudioMB string) (string, error) {
	formats := []string{"bestaudio/best"}
	if source.Platform == "bilibili" {
		// Bilibili's CDN occasionally returns 567 for one audio mirror/format.
		// Try the common AAC qualities and refresh the signed info JSON first.
		formats = []string{"bestaudio/best", "30280", "30232", "30216"}
	}
	var lastErr error
	for index, format := range formats {
		if index > 0 && source.Platform == "bilibili" {
			refreshed, err := run([]string{"--dump-single-json", "--skip-download", "--no-write-subs", "--no-write-auto-subs", "--", source.URL}, directory)
			if err == nil {
				_ = os.WriteFile(metadataPath, []byte(refreshed), 0o644)
			}
		}
		removeAudioFiles(directory)
		args := []string{"--load-info-json", metadataPath, "--format", format, "--no-write-subs", "--no-write-auto-subs", "--no-part"}
		if source.Platform == "bilibili" {
			args = append(args, "--referer", "https://www.bilibili.com/")
			args = appendBilibiliCookie(args)
		}
		args = append(args, "--max-filesize", maxAudioMB+"M", "--output", "audio.%(ext)s")
		if _, err := run(args, directory); err != nil {
			lastErr = err
			continue
		}
		entries, err := os.ReadDir(directory)
		if err != nil {
			lastErr = err
			continue
		}
		for _, entry := range entries {
			if audioFilePattern.MatchString(entry.Name()) {
				return entry.Name(), nil
			}
		}
		lastErr = errors.New("音频文件为空")
	}
	if source.Platform == "bilibili" {
		return "", errors.New("B站音轨读取失败，通常需要登录 Cookie；请在 .env 的 YTDLP_COOKIES_FILE 配置已登录 B站导出的 Cookie 后重试（该视频没有现成字幕）")
	}
	if lastErr != nil {
		return "", lastErr
	}
	return "", errors.New("未能获取音轨，可能受到平台访问限制或文件大小限制")
}

func removeAudioFiles(directory string) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if audioFilePattern.MatchString(entry.Name()) {
			_ = os.Remove(filepath.Join(directory, entry.Name()))
		}
	}
}

func cleanupSubtitles(directory string) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "subtitle.") {
			os.Remove(filepath.Join(directory, entry.Name()))
		}
	}
}

func hasAudio(metadata VideoMetadata) bool {
	for _, format := range metadata.Formats {
		if format.ACodec != nil && *format.ACodec != "" && *format.ACodec != "none" {
			return true
		}
	}
	return metadata.ACodec != nil && *metadata.ACodec != "" && *metadata.ACodec != "none"
}

func processEnv(name, fallback string) string {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	return value
}
