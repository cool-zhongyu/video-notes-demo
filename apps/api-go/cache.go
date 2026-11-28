package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

type MetadataFunc func(url string) (VideoFingerprint, error)

type acquisitionOutcome struct {
	Cached    bool
	Modified  bool
	ParsedAt  string
	CheckedAt string
	Signature string
}

func (s *TaskService) videoLock(videoID string) *sync.Mutex {
	value, _ := s.videoLocks.LoadOrStore(videoID, &sync.Mutex{})
	return value.(*sync.Mutex)
}

func (s *TaskService) progressTask(task *StoredTask, message string, percent int) error {
	s.mu.Lock()
	task.Message = message
	task.Progress = percent
	task.UpdatedAt = nowISO()
	s.mu.Unlock()
	return s.save()
}

func formatOptionalTime(value *time.Time) string {
	if value == nil {
		return ""
	}
	return value.UTC().Format("2006-01-02T15:04:05.000Z")
}

func contentFromCache(cache *VideoCache) AcquiredContent {
	source := cache.Source
	if source == "" {
		source = "platform"
	}
	timestampSource := "unavailable"
	if hasAnyTimestamp(cache.Segments) {
		timestampSource = "platform"
	}
	title := cache.Video.Title
	if title == "" {
		title = "分享的视频"
	}
	return AcquiredContent{
		Title:            title,
		Segments:         cache.Segments,
		TranscriptSource: source,
		SubtitleLanguage: cache.Language,
		TimestampSource:  timestampSource,
	}
}

// acquireForTask checks the cached subtitle for this link before invoking
// yt-dlp/ASR. If the video metadata changed, it falls through to a full
// re-acquisition and updates the cache afterwards.
func (s *TaskService) acquireForTask(task *StoredTask) (AcquiredContent, acquisitionOutcome, error) {
	if task.URL == nil {
		return AcquiredContent{}, acquisitionOutcome{}, errors.New("链接为空")
	}
	videoID := videoIdentityForTask(task).ID
	lock := s.videoLock(videoID)
	lock.Lock()
	defer lock.Unlock()

	var cache *VideoCache
	if s.db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		loaded, err := s.db.GetVideoCache(ctx, videoID)
		cancel()
		if err != nil {
			s.logger.Printf("读取视频缓存失败：%v", err)
		} else {
			cache = loaded
		}
	}
	if cache != nil && len(cache.Segments) == 0 {
		if fallback := s.latestTaskForVideo(videoID); fallback != nil {
			cache.Segments = fallback.Segments
			cache.Source = derefString(fallback.TranscriptSource)
			cache.Language = derefString(fallback.SubtitleLanguage)
			if fallback.VideoParsedAt != "" {
				if parsed, err := time.Parse(time.RFC3339Nano, fallback.VideoParsedAt); err == nil {
					cache.LastParsedAt = &parsed
				}
			}
		}
	}

	var fingerprint VideoFingerprint
	fingerprintErr := errors.New("未配置视频信息检查")
	if s.metadataFn != nil {
		fingerprint, fingerprintErr = s.metadataFn(*task.URL)
	}

	now := time.Now().UTC()
	if cache != nil && len(cache.Segments) > 0 {
		if s.metadataFn == nil || fingerprintErr != nil {
			if s.db != nil {
				_ = s.db.UpdateVideoCheck(context.Background(), videoID, cache.MetadataSignature, now, "")
			}
			_ = s.progressTask(task, "无法检查视频更新，复用上次解析的字幕", 20)
			return contentFromCache(cache), acquisitionOutcome{
				Cached: true, ParsedAt: formatOptionalTime(cache.LastParsedAt), CheckedAt: now.Format(time.RFC3339),
			}, nil
		}
		if cache.MetadataSignature != "" && fingerprint.Signature == cache.MetadataSignature {
			if s.db != nil {
				_ = s.db.UpdateVideoCheck(context.Background(), videoID, cache.MetadataSignature, now, fingerprint.ModifiedAt)
			}
			_ = s.progressTask(task, "视频未更新，复用已解析字幕", 20)
			return contentFromCache(cache), acquisitionOutcome{
				Cached: true, ParsedAt: formatOptionalTime(cache.LastParsedAt), CheckedAt: now.Format(time.RFC3339),
			}, nil
		}
		if cache.MetadataSignature != "" {
			_ = s.progressTask(task, "检测到视频更新，正在重新解析", 5)
		}
	}

	if fingerprintErr != nil && cache == nil {
		// Let the normal acquisition path produce the actionable platform error.
		s.logger.Printf("视频信息检查失败，继续完整解析：%v", fingerprintErr)
	}
	content, err := s.media(*task.URL, func(message string, percent int) error {
		return s.progressTask(task, message, percent)
	})
	if err != nil {
		return AcquiredContent{}, acquisitionOutcome{}, err
	}
	outcome := acquisitionOutcome{
		ParsedAt:  now.Format(time.RFC3339),
		CheckedAt: now.Format(time.RFC3339),
		Signature: fingerprint.Signature,
		Modified:  cache != nil && cache.MetadataSignature != "" && fingerprint.Signature != "" && fingerprint.Signature != cache.MetadataSignature,
	}
	return content, outcome, nil
}

func (s *TaskService) latestTaskForVideo(videoID string) *StoredTask {
	s.mu.Lock()
	defer s.mu.Unlock()
	var latest *StoredTask
	for _, id := range s.order {
		task := s.records[id]
		if task == nil || task.Status != statusCompleted || len(task.Segments) == 0 {
			continue
		}
		if videoIdentityForTask(task).ID != videoID {
			continue
		}
		if latest == nil || task.CreatedAt > latest.CreatedAt {
			latest = task
		}
	}
	return latest
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func (s *TaskService) cacheAcquired(task *StoredTask, outcome acquisitionOutcome) {
	if s.db == nil || outcome.Signature == "" {
		return
	}
	videoID := videoIdentityForTask(task).ID
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := s.db.UpdateVideoParsed(ctx, videoID, outcome.Signature, time.Now().UTC()); err != nil {
		s.logger.Printf("更新视频解析时间失败：%v", err)
	}
	if s.rag != nil {
		if _, err := s.rag.SaveSubtitle(ctx, task); err != nil {
			s.logger.Printf("保存字幕缓存失败：%v", err)
		}
	}
}

func cacheStatusMessage(outcome acquisitionOutcome) string {
	if outcome.Cached {
		if outcome.ParsedAt != "" {
			return fmt.Sprintf("复用已解析字幕（解析于 %s）", outcome.ParsedAt)
		}
		return "复用已解析字幕"
	}
	if outcome.Modified {
		return "视频有更新，已重新解析"
	}
	return "字幕解析完成，已写入缓存"
}
