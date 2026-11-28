package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func sanitizeVideoURL(raw string) string {
	value := strings.TrimSpace(raw)
	// Share texts and mobile keyboards often turn the query delimiter into a
	// full-width question mark, or URL-encode it into the path.
	value = strings.ReplaceAll(value, "？", "?")
	value = strings.ReplaceAll(value, "％", "%")
	value = strings.ReplaceAll(value, "＆", "&")
	value = strings.ReplaceAll(value, "＝", "=")
	value = strings.ReplaceAll(value, "%EF%BC%9F", "?")
	value = strings.ReplaceAll(value, "%ef%bc%9f", "?")
	value = strings.TrimRight(value, "）)，。；！、")
	return value
}

func normalizeVideoURL(raw string) string {
	parsed, err := url.Parse(sanitizeVideoURL(raw))
	if err != nil {
		return sanitizeVideoURL(raw)
	}
	parsed.Fragment = ""
	parsed.Host = strings.ToLower(parsed.Host)
	query := parsed.Query()
	for key := range query {
		lower := strings.ToLower(key)
		if lower == "t" || lower == "si" || lower == "feature" || strings.HasPrefix(lower, "utm_") {
			query.Del(key)
			continue
		}
		// Bilibili share links append tracking parameters that do not identify
		// the video and can make yt-dlp request an invalid page.
		switch lower {
		case "share_source", "vd_source", "spm_id_from", "from", "seid", "share_medium", "share_plat", "share_session_id", "share_tag", "unique_k", "bbid":
			query.Del(key)
		}
	}
	parsed.RawQuery = query.Encode()
	parsed.Path = strings.TrimSuffix(parsed.Path, "/")
	return parsed.String()
}

func externalVideoID(platform, raw string) string {
	parsed, err := url.Parse(sanitizeVideoURL(raw))
	if err != nil {
		return ""
	}
	host := strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(parsed.Hostname(), "www."), "m."))
	path := strings.Trim(parsed.Path, "/")
	parts := strings.Split(path, "/")
	switch platform {
	case "youtube":
		if host == "youtu.be" && len(parts) > 0 {
			return parts[0]
		}
		if host == "youtube.com" {
			if value := parsed.Query().Get("v"); value != "" {
				return value
			}
			if len(parts) >= 2 && (parts[0] == "shorts" || parts[0] == "embed" || parts[0] == "live") {
				return parts[1]
			}
		}
	case "bilibili":
		if host == "b23.tv" && len(parts) > 0 {
			return "b23:" + parts[0]
		}
		for _, part := range parts {
			if strings.HasPrefix(part, "BV") || strings.HasPrefix(part, "av") {
				return part
			}
		}
	}
	return ""
}

// videoIdentityForTask is deliberately stable: the same link (or YouTube video
// reached through youtu.be/watch/shorts) maps to one subtitle file and one index
// document, regardless of how many tasks reference it.
func videoIdentityForTask(task *StoredTask) VideoRecord {
	record := VideoRecord{ID: "", Platform: task.Platform, Title: task.Title}
	if task.URL != nil {
		record.URL = *task.URL
	}
	if record.URL != "" {
		normalized := normalizeVideoURL(record.URL)
		record.URL = normalized
		external := externalVideoID(task.Platform, normalized)
		if external != "" {
			record.ID = task.Platform + ":" + external
		} else {
			sum := sha256.Sum256([]byte(task.Platform + "|" + normalized))
			record.ID = task.Platform + ":" + hex.EncodeToString(sum[:])[:24]
		}
		record.ExternalID = external
		return record
	}
	record.ID = task.Source + ":" + task.ID
	return record
}

func yamlValue(value string) string {
	return strconv.Quote(strings.ReplaceAll(value, "\n", " "))
}

func subtitleTimestamp(start *float64) string {
	if start == nil {
		return ""
	}
	total := int(*start)
	return fmt.Sprintf("[%02d:%02d:%02d] ", total/3600, (total/60)%60, total%60)
}

func canonicalSubtitleMarkdown(task *StoredTask, video VideoRecord) string {
	var builder strings.Builder
	builder.WriteString("---\n")
	builder.WriteString("video_id: " + yamlValue(video.ID) + "\n")
	builder.WriteString("title: " + yamlValue(task.Title) + "\n")
	builder.WriteString("url: " + yamlValue(video.URL) + "\n")
	builder.WriteString("platform: " + yamlValue(task.Platform) + "\n")
	if task.TranscriptSource != nil {
		builder.WriteString("transcript_source: " + yamlValue(*task.TranscriptSource) + "\n")
	}
	if task.SubtitleLanguage != nil {
		builder.WriteString("language: " + yamlValue(*task.SubtitleLanguage) + "\n")
	}
	builder.WriteString("---\n\n")
	title := strings.ReplaceAll(strings.TrimSpace(task.Title), "\n", " ")
	builder.WriteString("# " + title + "\n\n")
	for _, segment := range task.Segments {
		text := strings.ReplaceAll(strings.TrimSpace(segment.Text), "\n", " ")
		builder.WriteString(subtitleTimestamp(segment.Start))
		builder.WriteString(text)
		builder.WriteString("\n")
	}
	if !strings.HasSuffix(builder.String(), "\n") {
		builder.WriteString("\n")
	}
	return builder.String()
}

func subtitleSHA256(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func safeVideoDirectory(videoID string) string {
	var builder strings.Builder
	for _, char := range videoID {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') || char == '.' || char == '_' || char == '-' {
			builder.WriteRune(char)
		} else {
			builder.WriteRune('_')
		}
	}
	value := strings.Trim(builder.String(), "._-")
	if value == "" {
		value = "video"
	}
	return value
}

func saveSubtitleFile(directory, videoID, content string) (string, int64, error) {
	hash := subtitleSHA256(content)
	relative := filepath.Join("subtitles", safeVideoDirectory(videoID), hash[:16]+".md")
	absolute := filepath.Join(directory, relative)
	if err := os.MkdirAll(filepath.Dir(absolute), 0o755); err != nil {
		return "", 0, err
	}
	temporary := absolute + ".tmp"
	if err := os.WriteFile(temporary, []byte(content), 0o644); err != nil {
		return "", 0, err
	}
	if err := os.Rename(temporary, absolute); err != nil {
		os.Remove(temporary)
		return "", 0, err
	}
	return relative, int64(len(content)), nil
}

func subtitleFileAbsolute(directory, relative string) string {
	if filepath.IsAbs(relative) {
		return relative
	}
	return filepath.Join(directory, relative)
}
