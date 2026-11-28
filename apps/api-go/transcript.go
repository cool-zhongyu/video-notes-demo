package main

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var (
	tagPattern     = regexp.MustCompile(`<[^>]*>`)
	cuePattern     = regexp.MustCompile(`^(\d{1,3}:\d{2}(:\d{2})?[.,]\d{1,3})\s*-->\s*(\d{1,3}:\d{2}(:\d{2})?[.,]\d{1,3})`)
	stampedPattern = regexp.MustCompile(`^\[?(\d{1,3}:\d{2}(:\d{2})?)\]?\s+(.+)$`)
	vttStart       = regexp.MustCompile(`^\s*WEBVTT`)
	vttMeta        = regexp.MustCompile(`^(Kind|Language|X-TIMESTAMP-MAP):`)
	vttBlock       = regexp.MustCompile(`^(NOTE|STYLE|REGION)(\s|$)`)
	vttHeader      = regexp.MustCompile(`^WEBVTT(\s|$)`)
	linkPattern    = regexp.MustCompile(`(?i)https?://[^\s<>"「」]+`)
)

// parseTranscript accepts SRT, VTT, "[00:00] text" lines and plain text.
func parseTranscript(raw string) ([]Segment, error) {
	raw = strings.TrimPrefix(raw, "\uFEFF")
	raw = strings.ReplaceAll(raw, "\r", "")
	lines := strings.Split(raw, "\n")
	output := make([]Segment, 0)
	var start, end *float64

	push := func(text string) {
		clean := strings.TrimSpace(tagPattern.ReplaceAllString(text, ""))
		if clean == "" {
			return
		}
		runes := []rune(clean)
		// Split large paragraphs so every piece participates in the summary pipeline.
		for i := 0; i < len(runes); i += 700 {
			stop := i + 700
			if stop > len(runes) {
				stop = len(runes)
			}
			output = append(output, Segment{ID: fmt.Sprintf("s%d", len(output)+1), Start: start, End: end, Text: string(runes[i:stop])})
		}
	}

	isVTT := vttStart.MatchString(raw)
	inMetadata := false
	for index := 0; index < len(lines); index++ {
		trimmed := strings.TrimSpace(lines[index])
		if isVTT && vttMeta.MatchString(trimmed) {
			continue
		}
		if trimmed == "" {
			inMetadata = false
			continue
		}
		if isVTT && vttBlock.MatchString(trimmed) {
			inMetadata = true
			continue
		}
		if inMetadata || vttHeader.MatchString(trimmed) {
			continue
		}
		// Skip cue identifiers only when followed by a timing line; keep numeric speech.
		if index+1 < len(lines) && strings.Contains(lines[index+1], "-->") {
			continue
		}
		if match := cuePattern.FindStringSubmatch(trimmed); match != nil {
			cueStart, err := parseClock(match[1])
			if err != nil {
				return nil, err
			}
			cueEnd, err := parseClock(match[3])
			if err != nil {
				return nil, err
			}
			if cueEnd < cueStart {
				return nil, badRequest("字幕结束时间早于开始时间")
			}
			start = ptr(cueStart)
			end = ptr(cueEnd)
			continue
		}
		if match := stampedPattern.FindStringSubmatch(trimmed); match != nil {
			stamp, err := parseClock(match[1])
			if err != nil {
				return nil, err
			}
			start = ptr(stamp)
			end = nil
			push(match[3])
			continue
		}
		push(trimmed)
	}
	if len(output) == 0 {
		return nil, badRequest("没有找到可用的字幕文本")
	}
	return output, nil
}

func parseClock(value string) (float64, error) {
	fields := strings.Split(strings.ReplaceAll(value, ",", "."), ":")
	numbers := make([]float64, len(fields))
	for index, field := range fields {
		number, err := strconv.ParseFloat(field, 64)
		if err != nil {
			return 0, badRequest("字幕时间格式不正确")
		}
		numbers[index] = number
	}
	for _, field := range numbers[1:] {
		if field < 0 || field >= 60 {
			return 0, badRequest("字幕时间格式不正确")
		}
	}
	total := 0.0
	for _, field := range numbers {
		total = total*60 + field
	}
	return total, nil
}

func identifyVideo(input string) (VideoSource, error) {
	match := linkPattern.FindString(input)
	if match == "" {
		return VideoSource{}, badRequest("请粘贴 YouTube 或 B站视频链接")
	}
	cleaned := sanitizeVideoURL(match)
	parsed, err := url.Parse(cleaned)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return VideoSource{}, badRequest("链接格式不正确")
	}
	if parsed.User != nil {
		_, hasPassword := parsed.User.Password()
		if parsed.User.Username() != "" || hasPassword {
			return VideoSource{}, badRequest("链接不能包含用户名或密码")
		}
	}
	host := strings.ToLower(parsed.Hostname())
	if strings.HasPrefix(host, "www.") {
		host = strings.TrimPrefix(host, "www.")
	} else if strings.HasPrefix(host, "m.") {
		host = strings.TrimPrefix(host, "m.")
	}
	switch host {
	case "youtube.com", "youtu.be":
		return VideoSource{URL: normalizeVideoURL(parsed.String()), Platform: "youtube"}, nil
	case "bilibili.com", "b23.tv":
		return VideoSource{URL: normalizeVideoURL(parsed.String()), Platform: "bilibili"}, nil
	default:
		return VideoSource{}, badRequest("目前只接收 YouTube、youtu.be、bilibili.com 和 b23.tv 链接")
	}
}

const sampleTranscript = `[00:00] 今天介绍如何把长视频变成可核对的视频笔记。完整流程包括接收链接、获取字幕、生成摘要以及回到原片核对。
[00:35] 手机端最简单的入口是系统分享。用户在视频应用点击分享，把链接发送给笔记应用。收到链接并不代表已经获得视频文件或字幕。
[01:10] 内容获取应优先使用可用字幕。没有字幕时，只有取得可处理的音频后才能做语音识别。如果无法获取内容，应提示导入字幕，不能根据标题编写总结。
[01:50] 长视频需要按主题和文本长度分段。每段先提炼要点，再合并为全片摘要。只检索几个片段不能代表完整视频，可能遗漏其他章节。
[02:30] 每条要点应保存来源片段编号。程序根据片段中的时间戳生成跳转地址。没有真实时间戳时，应显示未提供时间，不能按文字长度冒充精确时间。
[03:15] 后续追问可以按问题检索相关字幕，再让模型结合证据回答。字幕没有提到的信息要明确表示不知道，而不是自行补全。
[04:00] 手机提交任务后，下载、转写和总结放到后台。任务状态需要保存，这样用户离开应用后，处理仍然能够继续。
[04:45] 第一版先完成字幕、摘要、章节与追问，再增加关键帧和画面理解。幻灯片、代码和操作演示中的视觉细节不能只靠语音恢复。`
