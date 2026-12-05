// Package featurestore 持久化零模型视频特征。
package featurestore

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"time"

	_ "modernc.org/sqlite"

	"vfast/internal/feature"
	"vfast/internal/model"
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS item_features (
  item_id            TEXT PRIMARY KEY,
  source_fingerprint TEXT NOT NULL,
  media_fingerprint  TEXT,
  feature_version    INTEGER NOT NULL,
  duration_ms        INTEGER NOT NULL DEFAULT 0,
  frame_ts_ms        BLOB,
  frame_phash        BLOB,
  visual             BLOB,
  rhythm             BLOB,
  audio              BLOB,
  status             TEXT NOT NULL,
  error              TEXT,
  analyzed_at        INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_item_features_status
  ON item_features(status, feature_version);

CREATE TABLE IF NOT EXISTS analysis_runs (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  item_id     TEXT,
  status      TEXT NOT NULL,
  error       TEXT,
  started_at  INTEGER NOT NULL,
  finished_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS analysis_jobs (
  item_id            TEXT PRIMARY KEY,
  source_fingerprint TEXT NOT NULL,
  status             TEXT NOT NULL,
  attempts           INTEGER NOT NULL DEFAULT 0,
  next_attempt_at    INTEGER NOT NULL DEFAULT 0,
  error              TEXT,
  updated_at         INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_analysis_jobs_due
  ON analysis_jobs(status, next_attempt_at);
CREATE INDEX IF NOT EXISTS idx_analysis_runs_item
  ON analysis_runs(item_id);
`

// Store 是 analysis.db 的句柄。
type Store struct {
	db       *sql.DB
	lockPath string
}

// Open 打开或创建 analysis.db。
func Open(path string) (*Store, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=cache_size(-16384)&_pragma=temp_store(MEMORY)&_pragma=synchronous(NORMAL)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open analysis: %w", err)
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping analysis: %w", err)
	}
	return &Store{db: db, lockPath: path + ".lock"}, nil
}

// Close 关闭数据库。
func (s *Store) Close() error { return s.db.Close() }

// DB 暴露底层句柄，供运维与测试使用。
func (s *Store) DB() *sql.DB { return s.db }

// Migrate 建立表结构。
func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("migrate analysis: %w", err)
	}
	if err := s.ensureMediaFingerprint(ctx); err != nil {
		return fmt.Errorf("migrate media fingerprint: %w", err)
	}
	return nil
}

func (s *Store) ensureMediaFingerprint(ctx context.Context) error {
	var exists int
	const query = `SELECT COUNT(*) FROM pragma_table_info('item_features') WHERE name = 'media_fingerprint'`
	if err := s.db.QueryRowContext(ctx, query).Scan(&exists); err != nil {
		return err
	}
	if exists != 0 {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `ALTER TABLE item_features ADD COLUMN media_fingerprint TEXT`)
	if err != nil && s.db.QueryRowContext(ctx, query).Scan(&exists) == nil && exists != 0 {
		return nil
	}
	return err
}

// Save 写入一条特征。Status 为空时按 ok 处理。
func (s *Store) Save(ctx context.Context, value feature.Feature) error {
	if value.ItemID == "" {
		return fmt.Errorf("feature item_id 不能为空")
	}
	if value.Status == "" {
		value.Status = "ok"
	}
	if value.AnalyzedAt == 0 {
		value.AnalyzedAt = time.Now().Unix()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO item_features (
  item_id, source_fingerprint, media_fingerprint, feature_version, duration_ms,
  frame_ts_ms, frame_phash, visual, rhythm, audio,
  status, error, analyzed_at
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(item_id) DO UPDATE SET
  source_fingerprint=excluded.source_fingerprint,
  media_fingerprint=excluded.media_fingerprint,
  feature_version=excluded.feature_version,
  duration_ms=excluded.duration_ms,
  frame_ts_ms=excluded.frame_ts_ms,
  frame_phash=excluded.frame_phash,
  visual=excluded.visual,
  rhythm=excluded.rhythm,
  audio=excluded.audio,
  status=excluded.status,
  error=excluded.error,
  analyzed_at=excluded.analyzed_at`,
		value.ItemID,
		value.Fingerprint,
		value.MediaFingerprint,
		value.Version,
		value.DurationMS,
		encodeInt64s(value.FrameTimestampMS),
		encodeUint64s(value.FramePHash),
		encodeFloat32s(value.Visual),
		encodeFloat32s(value.Rhythm),
		encodeFloat32s(value.Audio),
		value.Status,
		value.Error,
		value.AnalyzedAt,
	)
	if err != nil {
		return fmt.Errorf("save feature %s: %w", value.ItemID, err)
	}
	return nil
}

// AdoptLegacy 让缺少媒体身份的旧特征沿用到当前条目。
func (s *Store) AdoptLegacy(ctx context.Context, item model.Item, value feature.Feature) (string, error) {
	if value.MediaFingerprint != "" || !value.Valid() || item.IsTVContainer() || item.ID != value.ItemID {
		return "", nil
	}
	info, err := os.Stat(item.Path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != item.SizeBytes {
		return "", nil
	}
	mtime := info.ModTime().UnixNano()
	if item.MediaMtimeNS != 0 && item.MediaMtimeNS != mtime || !value.LegacyAdoptable(item, mtime) {
		return "", nil
	}
	item.MediaMtimeNS = mtime
	media := feature.MediaFingerprintOf(item)
	result, err := s.db.ExecContext(ctx, `
UPDATE item_features SET source_fingerprint = ?, media_fingerprint = ?
WHERE item_id = ? AND source_fingerprint = ? AND analyzed_at = ?
  AND status = 'ok' AND feature_version = ? AND COALESCE(media_fingerprint, '') = ''`,
		item.Fingerprint, media, item.ID, value.Fingerprint, value.AnalyzedAt, value.Version)
	if err == nil {
		var changed int64
		changed, err = result.RowsAffected()
		if changed > 0 && err == nil {
			return media, nil
		}
	}
	if err != nil {
		return "", fmt.Errorf("adopt feature %s: %w", item.ID, err)
	}
	return "", nil
}

// SaveFailed 记录一次失败，不覆盖仍可用的旧特征。
func (s *Store) SaveFailed(ctx context.Context, itemID, fingerprint string, startedAt int64, cause error) error {
	message := ""
	if cause != nil {
		message = cause.Error()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO analysis_runs(item_id, status, error, started_at, finished_at)
VALUES(?,?,?,?,?)`,
		itemID, "failed", message, startedAt, time.Now().Unix())
	if err != nil {
		return fmt.Errorf("save analysis failure %s: %w", itemID, err)
	}
	return nil
}

// Job 是一条待分析任务。
type Job struct {
	ItemID      string
	Fingerprint string
	Attempts    int
}

func (s *Store) EnqueueBackfill(ctx context.Context, jobs []Job, retryFailed bool) ([]string, error) {
	if len(jobs) == 0 {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	statement, err := tx.PrepareContext(ctx, `
INSERT INTO analysis_jobs(item_id, source_fingerprint, status, updated_at)
VALUES (?, ?, 'pending', ?)
ON CONFLICT(item_id) DO UPDATE SET
  source_fingerprint = excluded.source_fingerprint,
  status = 'pending', attempts = 0, next_attempt_at = 0, error = NULL,
  updated_at = excluded.updated_at
WHERE analysis_jobs.source_fingerprint != excluded.source_fingerprint
   OR (? AND analysis_jobs.status = 'failed')`)
	if err != nil {
		return nil, err
	}
	defer statement.Close()
	now := time.Now().Unix()
	var added []string
	for _, job := range jobs {
		result, err := statement.ExecContext(ctx, job.ItemID, job.Fingerprint, now, retryFailed)
		if err != nil {
			return nil, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return nil, err
		}
		if count > 0 {
			added = append(added, job.ItemID)
		}
	}
	return added, tx.Commit()
}

// EnqueueJob 持久化一条待分析任务。
func (s *Store) EnqueueJob(ctx context.Context, itemID, fingerprint string) error {
	if itemID == "" {
		return fmt.Errorf("analysis job item_id 不能为空")
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO analysis_jobs(
  item_id, source_fingerprint, status, attempts, next_attempt_at, updated_at
) VALUES(?,?,?,0,0,?)
ON CONFLICT(item_id) DO UPDATE SET
  source_fingerprint=excluded.source_fingerprint,
  status='pending',
  attempts=0,
  next_attempt_at=0,
  error='',
  updated_at=excluded.updated_at`,
		itemID, fingerprint, "pending", time.Now().Unix())
	if err != nil {
		return fmt.Errorf("enqueue analysis job %s: %w", itemID, err)
	}
	return nil
}

// DeleteJob 删除已完成或不再需要的任务。
func (s *Store) DeleteJob(ctx context.Context, itemID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM analysis_jobs WHERE item_id = ?`, itemID)
	if err != nil {
		return fmt.Errorf("delete analysis job %s: %w", itemID, err)
	}
	return nil
}

// FailJob 记录失败并安排退避重试。
func (s *Store) FailJob(ctx context.Context, itemID string, cause error) error {
	message := ""
	if cause != nil {
		message = cause.Error()
	}
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, `
UPDATE analysis_jobs SET
  attempts = attempts + 1,
  status = CASE WHEN attempts + 1 >= 3 THEN 'failed' ELSE 'pending' END,
  next_attempt_at = CASE
    WHEN attempts + 1 >= 3 THEN 0
    WHEN attempts = 0 THEN ? + 60
    WHEN attempts = 1 THEN ? + 300
    ELSE ? + 1800
  END,
  error = ?,
  updated_at = ?
WHERE item_id = ?`,
		now, now, now, message, now, itemID)
	if err != nil {
		return fmt.Errorf("fail analysis job %s: %w", itemID, err)
	}
	return nil
}

// DueJobs 返回已经到重试时间的任务。
func (s *Store) DueJobs(ctx context.Context, limit int) ([]Job, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT item_id, source_fingerprint, attempts
FROM analysis_jobs
WHERE status = 'pending' AND next_attempt_at <= ?
ORDER BY updated_at, item_id
LIMIT ?`, time.Now().Unix(), limit)
	if err != nil {
		return nil, fmt.Errorf("query due jobs: %w", err)
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		var job Job
		if err := rows.Scan(&job.ItemID, &job.Fingerprint, &job.Attempts); err != nil {
			return nil, fmt.Errorf("scan due job: %w", err)
		}
		out = append(out, job)
	}
	return out, rows.Err()
}

// PendingJobs 返回当前待处理任务数。
func (s *Store) PendingJobs(ctx context.Context) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM analysis_jobs WHERE status = 'pending'`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count analysis jobs: %w", err)
	}
	return count, nil
}

// LoadAll 读取全部特征，包括失败记录。
func (s *Store) LoadAll(ctx context.Context) ([]feature.Feature, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT item_id, source_fingerprint, COALESCE(media_fingerprint, ''), feature_version, duration_ms,
       frame_ts_ms, frame_phash, visual, rhythm, audio,
       status, error, analyzed_at
FROM item_features`)
	if err != nil {
		return nil, fmt.Errorf("query features: %w", err)
	}
	defer rows.Close()

	var out []feature.Feature
	for rows.Next() {
		value, err := scanFeature(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("scan features: %w", err)
	}
	return out, nil
}

// Get 读取单个条目的特征。
func (s *Store) Get(ctx context.Context, itemID string) (feature.Feature, bool, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT item_id, source_fingerprint, COALESCE(media_fingerprint, ''), feature_version, duration_ms,
       frame_ts_ms, frame_phash, visual, rhythm, audio,
       status, error, analyzed_at
FROM item_features WHERE item_id = ?`, itemID)
	value, err := scanFeature(row)
	if err == sql.ErrNoRows {
		return feature.Feature{}, false, nil
	}
	if err != nil {
		return feature.Feature{}, false, err
	}
	return value, true, nil
}

// Delete 删除条目的特征。
func (s *Store) Delete(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete features: %w", err)
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `DELETE FROM item_features WHERE item_id = ?`, id); err != nil {
			return fmt.Errorf("delete feature %s: %w", id, err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM analysis_jobs WHERE item_id = ?`, id); err != nil {
			return fmt.Errorf("delete analysis job %s: %w", id, err)
		}
	}
	return tx.Commit()
}

// Stats 是分析库的概要。
type Stats struct {
	Total                int   `json:"total"`
	OK                   int   `json:"ok"`
	Failed               int   `json:"failed"`
	LastAnalyzedAt       int64 `json:"last_analyzed_at"`
	WithMediaFingerprint int   `json:"-"`
}

// Stats 返回分析库概要。
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	var out Stats
	err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*),
       COALESCE(SUM(CASE WHEN status='ok' THEN 1 ELSE 0 END), 0),
       COALESCE((
         SELECT COUNT(DISTINCT r.item_id)
         FROM analysis_runs r
         LEFT JOIN item_features f
           ON f.item_id = r.item_id AND f.status = 'ok'
         WHERE r.status = 'failed' AND f.item_id IS NULL
       ), 0),
       COALESCE(MAX(analyzed_at), 0),
       COUNT(NULLIF(media_fingerprint, ''))
FROM item_features`).Scan(&out.Total, &out.OK, &out.Failed, &out.LastAnalyzedAt, &out.WithMediaFingerprint)
	if err != nil {
		return Stats{}, fmt.Errorf("analysis stats: %w", err)
	}
	return out, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

// scanFeature 把一行特征记录解码为领域对象。
func scanFeature(row rowScanner) (feature.Feature, error) {
	var (
		value       feature.Feature
		frameTimes  []byte
		frameHashes []byte
		visual      []byte
		rhythm      []byte
		audio       []byte
	)
	if err := row.Scan(
		&value.ItemID,
		&value.Fingerprint,
		&value.MediaFingerprint,
		&value.Version,
		&value.DurationMS,
		&frameTimes,
		&frameHashes,
		&visual,
		&rhythm,
		&audio,
		&value.Status,
		&value.Error,
		&value.AnalyzedAt,
	); err != nil {
		return feature.Feature{}, err
	}
	value.FrameTimestampMS = decodeInt64s(frameTimes)
	value.FramePHash = decodeUint64s(frameHashes)
	value.Visual = decodeFloat32s(visual)
	value.Rhythm = decodeFloat32s(rhythm)
	value.Audio = decodeFloat32s(audio)
	return value, nil
}

// encodeInt64s 把 int64 切片编码为 little-endian 字节串。
func encodeInt64s(values []int64) []byte {
	if len(values) == 0 {
		return nil
	}
	out := make([]byte, len(values)*8)
	for i, value := range values {
		binary.LittleEndian.PutUint64(out[i*8:], uint64(value))
	}
	return out
}

// decodeInt64s 解码 int64 字节串；长度不足一个元素时返回 nil。
func decodeInt64s(data []byte) []int64 {
	if len(data) < 8 {
		return nil
	}
	out := make([]int64, len(data)/8)
	for i := range out {
		out[i] = int64(binary.LittleEndian.Uint64(data[i*8:]))
	}
	return out
}

// encodeUint64s 把 uint64 切片编码为 little-endian 字节串。
func encodeUint64s(values []uint64) []byte {
	if len(values) == 0 {
		return nil
	}
	out := make([]byte, len(values)*8)
	for i, value := range values {
		binary.LittleEndian.PutUint64(out[i*8:], value)
	}
	return out
}

// decodeUint64s 解码 uint64 字节串；长度不足一个元素时返回 nil。
func decodeUint64s(data []byte) []uint64 {
	if len(data) < 8 {
		return nil
	}
	out := make([]uint64, len(data)/8)
	for i := range out {
		out[i] = binary.LittleEndian.Uint64(data[i*8:])
	}
	return out
}

// encodeFloat32s 把 float32 切片编码为 IEEE-754 little-endian 字节串。
func encodeFloat32s(values []float32) []byte {
	if len(values) == 0 {
		return nil
	}
	out := make([]byte, len(values)*4)
	for i, value := range values {
		binary.LittleEndian.PutUint32(out[i*4:], math.Float32bits(value))
	}
	return out
}

// decodeFloat32s 解码 float32 字节串；长度不足一个元素时返回 nil。
func decodeFloat32s(data []byte) []float32 {
	if len(data) < 4 {
		return nil
	}
	out := make([]float32, len(data)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[i*4:]))
	}
	return out
}
