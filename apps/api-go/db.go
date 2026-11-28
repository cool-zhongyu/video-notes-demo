package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type database struct {
	pool *pgxpool.Pool
}

type VideoRecord struct {
	ID         string
	Platform   string
	URL        string
	Title      string
	ExternalID string
}

type SubtitleRecord struct {
	VideoID   string
	TaskID    string
	SHA256    string
	Format    string
	Source    string
	Language  string
	Path      string
	SizeBytes int64
	Segments  []Segment
}

type VideoCache struct {
	Video             VideoRecord
	MetadataSignature string
	LastParsedAt      *time.Time
	LastCheckedAt     *time.Time
	SubtitleSHA256    string
	SubtitlePath      string
	Source            string
	Language          string
	Segments          []Segment
}

var schemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS tasks (
		id text PRIMARY KEY,
		data jsonb NOT NULL,
		updated_at timestamptz NOT NULL DEFAULT now()
	)`,
	`CREATE TABLE IF NOT EXISTS videos (
		id text PRIMARY KEY,
		platform text NOT NULL,
		url text NOT NULL,
		title text NOT NULL,
		external_id text,
		created_at timestamptz NOT NULL DEFAULT now(),
		updated_at timestamptz NOT NULL DEFAULT now()
	)`,
	`CREATE TABLE IF NOT EXISTS subtitle_files (
		id bigserial PRIMARY KEY,
		video_id text NOT NULL REFERENCES videos(id) ON DELETE CASCADE,
		task_id text,
		sha256 text NOT NULL,
		format text NOT NULL,
		source text,
		language text,
		path text NOT NULL,
		size_bytes bigint NOT NULL,
		is_current boolean NOT NULL DEFAULT true,
		created_at timestamptz NOT NULL DEFAULT now(),
		UNIQUE (video_id, sha256)
	)`,
	`CREATE INDEX IF NOT EXISTS subtitle_files_video_idx ON subtitle_files (video_id, created_at DESC)`,
	`CREATE TABLE IF NOT EXISTS chunks (
		id text PRIMARY KEY,
		video_id text NOT NULL REFERENCES videos(id) ON DELETE CASCADE,
		task_id text,
		ordinal int NOT NULL,
		text text NOT NULL,
		start_sec double precision,
		end_sec double precision,
		segment_ids jsonb NOT NULL,
		tokens int NOT NULL,
		chunker_version text NOT NULL,
		indexed_at timestamptz
	)`,
	`CREATE INDEX IF NOT EXISTS chunks_video_idx ON chunks (video_id, ordinal)`,
	`CREATE INDEX IF NOT EXISTS chunks_task_idx ON chunks (task_id)`,
	`ALTER TABLE videos ADD COLUMN IF NOT EXISTS metadata_signature text`,
	`ALTER TABLE videos ADD COLUMN IF NOT EXISTS last_parsed_at timestamptz`,
	`ALTER TABLE videos ADD COLUMN IF NOT EXISTS last_checked_at timestamptz`,
	`ALTER TABLE videos ADD COLUMN IF NOT EXISTS video_modified_at text`,
	`ALTER TABLE subtitle_files ADD COLUMN IF NOT EXISTS segments jsonb NOT NULL DEFAULT '[]'::jsonb`,
	`CREATE TABLE IF NOT EXISTS qa_messages (
		id text PRIMARY KEY,
		task_id text NOT NULL,
		role text NOT NULL,
		text text NOT NULL,
		answer jsonb,
		duration_ms bigint NOT NULL DEFAULT 0,
		created_at timestamptz NOT NULL DEFAULT now()
	)`,
	`CREATE INDEX IF NOT EXISTS qa_messages_task_idx ON qa_messages (task_id, created_at)`,
}

func openDatabase(ctx context.Context, url string) (*database, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("PostgreSQL 连接失败: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("PostgreSQL 不可用: %w", err)
	}
	db := &database{pool: pool}
	for _, statement := range schemaStatements {
		if _, err := pool.Exec(ctx, statement); err != nil {
			pool.Close()
			return nil, fmt.Errorf("数据库迁移失败: %w", err)
		}
	}
	return db, nil
}

func (db *database) Close() {
	if db != nil && db.pool != nil {
		db.pool.Close()
	}
}

func (db *database) LoadTasks(ctx context.Context) ([]*StoredTask, error) {
	rows, err := db.pool.Query(ctx, `SELECT data FROM tasks ORDER BY updated_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tasks := make([]*StoredTask, 0)
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var task StoredTask
		if err := json.Unmarshal(raw, &task); err != nil {
			return nil, fmt.Errorf("任务数据损坏: %w", err)
		}
		tasks = append(tasks, &task)
	}
	return tasks, rows.Err()
}

func (db *database) SaveTasks(ctx context.Context, tasks []*StoredTask) error {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, task := range tasks {
		raw, err := json.Marshal(task)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO tasks (id, data, updated_at) VALUES ($1, $2, now())
			ON CONFLICT (id) DO UPDATE SET data = EXCLUDED.data, updated_at = now()
		`, task.ID, string(raw)); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (db *database) UpsertVideo(ctx context.Context, video VideoRecord) error {
	_, err := db.pool.Exec(ctx, `
		INSERT INTO videos (id, platform, url, title, external_id)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''))
		ON CONFLICT (id) DO UPDATE SET
			platform = EXCLUDED.platform,
			url = EXCLUDED.url,
			title = EXCLUDED.title,
			external_id = EXCLUDED.external_id,
			updated_at = now()
	`, video.ID, video.Platform, video.URL, video.Title, video.ExternalID)
	return err
}

// SaveSubtitle keeps every distinct subtitle version but marks only the latest one current.
func (db *database) SaveSubtitle(ctx context.Context, subtitle SubtitleRecord) error {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE subtitle_files SET is_current = false WHERE video_id = $1`, subtitle.VideoID); err != nil {
		return err
	}
	segments, err := json.Marshal(subtitle.Segments)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO subtitle_files (video_id, task_id, sha256, format, source, language, path, size_bytes, segments, is_current)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), $7, $8, $9, true)
		ON CONFLICT (video_id, sha256) DO UPDATE SET
			task_id = EXCLUDED.task_id,
			source = EXCLUDED.source,
			language = EXCLUDED.language,
			path = EXCLUDED.path,
			size_bytes = EXCLUDED.size_bytes,
			segments = EXCLUDED.segments,
			is_current = true,
			created_at = now()
	`, subtitle.VideoID, subtitle.TaskID, subtitle.SHA256, subtitle.Format, subtitle.Source, subtitle.Language, subtitle.Path, subtitle.SizeBytes, string(segments)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (db *database) ReplaceChunks(ctx context.Context, videoID, taskID string, chunks []Chunk, texts []string) error {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM chunks WHERE video_id = $1`, videoID); err != nil {
		return err
	}
	for index, chunk := range chunks {
		segmentIDs, err := json.Marshal(chunk.SegmentIDs)
		if err != nil {
			return err
		}
		var start, end any
		if chunk.Start != nil {
			start = *chunk.Start
		}
		if chunk.End != nil {
			end = *chunk.End
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO chunks (id, video_id, task_id, ordinal, text, start_sec, end_sec, segment_ids, tokens, chunker_version, indexed_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, now())
		`, videoID+":"+chunk.ID, videoID, taskID, chunk.Ordinal, texts[index], start, end, string(segmentIDs), chunk.Tokens, chunkerVersion); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (db *database) GetVideoCache(ctx context.Context, videoID string) (*VideoCache, error) {
	row := db.pool.QueryRow(ctx, `
		SELECT v.id, v.platform, v.url, v.title, COALESCE(v.external_id, ''),
		       COALESCE(v.metadata_signature, ''), v.last_parsed_at, v.last_checked_at,
		       COALESCE(s.sha256, ''), COALESCE(s.path, ''), COALESCE(s.source, ''),
		       COALESCE(s.language, ''), COALESCE(s.segments, '[]'::jsonb)
		FROM videos v
		LEFT JOIN subtitle_files s ON s.video_id = v.id AND s.is_current
		WHERE v.id = $1
	`, videoID)
	var cache VideoCache
	var segments []byte
	err := row.Scan(&cache.Video.ID, &cache.Video.Platform, &cache.Video.URL, &cache.Video.Title, &cache.Video.ExternalID,
		&cache.MetadataSignature, &cache.LastParsedAt, &cache.LastCheckedAt,
		&cache.SubtitleSHA256, &cache.SubtitlePath, &cache.Source, &cache.Language, &segments)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(segments) > 0 {
		_ = json.Unmarshal(segments, &cache.Segments)
	}
	return &cache, nil
}

func (db *database) UpdateVideoCheck(ctx context.Context, videoID, signature string, checkedAt time.Time, modifiedAt string) error {
	_, err := db.pool.Exec(ctx, `
		UPDATE videos SET metadata_signature = NULLIF($2, ''), last_checked_at = $3,
			video_modified_at = NULLIF($4, ''), updated_at = now()
		WHERE id = $1
	`, videoID, signature, checkedAt, modifiedAt)
	return err
}

func (db *database) UpdateVideoParsed(ctx context.Context, videoID, signature string, parsedAt time.Time) error {
	_, err := db.pool.Exec(ctx, `
		UPDATE videos SET metadata_signature = NULLIF($2, ''), last_parsed_at = $3,
			last_checked_at = $3, updated_at = now()
		WHERE id = $1
	`, videoID, signature, parsedAt)
	return err
}

func (db *database) SaveQAMessage(ctx context.Context, message QAMessage) error {
	var answer any
	if message.Answer != nil {
		raw, err := json.Marshal(message.Answer)
		if err != nil {
			return err
		}
		answer = string(raw)
	}
	_, err := db.pool.Exec(ctx, `
		INSERT INTO qa_messages (id, task_id, role, text, answer, duration_ms)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, message.ID, message.TaskID, message.Role, message.Text, answer, message.DurationMs)
	return err
}

func (db *database) ListQAMessages(ctx context.Context, taskID string) ([]QAMessage, error) {
	rows, err := db.pool.Query(ctx, `
		SELECT id, role, text, answer, duration_ms,
		       to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')
		FROM qa_messages WHERE task_id = $1 ORDER BY created_at ASC, id ASC
	`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := make([]QAMessage, 0)
	for rows.Next() {
		var message QAMessage
		var answer []byte
		message.TaskID = taskID
		if err := rows.Scan(&message.ID, &message.Role, &message.Text, &answer, &message.DurationMs, &message.CreatedAt); err != nil {
			return nil, err
		}
		if len(answer) > 0 {
			var parsed Answer
			if err := json.Unmarshal(answer, &parsed); err == nil {
				message.Answer = &parsed
			}
		}
		messages = append(messages, message)
	}
	return messages, rows.Err()
}

func (db *database) Ping(ctx context.Context) error {
	if db == nil || db.pool == nil {
		return errors.New("数据库未配置")
	}
	return db.pool.Ping(ctx)
}
