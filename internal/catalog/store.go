// Package catalog 负责 catalog.db 的读写。
//
// 写入者是扫描器（唯一），读取方是索引构建与 API。
package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"vfast/internal/model"
)

const (
	writeCacheSize              = -65536
	readCacheSize               = -8192
	maxReadConnsCap             = 8
	fullRelationAttachThreshold = 400
)

var writePragmas = fmt.Sprintf("_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"+
	"&_pragma=cache_size(%d)&_pragma=temp_store(MEMORY)&_pragma=synchronous(NORMAL)", writeCacheSize)

var readPragmas = fmt.Sprintf("_pragma=busy_timeout(5000)&_pragma=query_only(1)&_pragma=foreign_keys(1)"+
	"&_pragma=cache_size(%d)&_pragma=temp_store(MEMORY)", readCacheSize)

var memoryStoreCounter atomic.Uint64

// Store 是 catalog.db 的句柄。
type Store struct {
	db     *sql.DB
	readDB *sql.DB

	syncMu         sync.Mutex
	inFlightWrites int
	writeSeq       uint64
}

// WriteSync 返回当前已提交写入序号以及此刻是否没有在途写事务。
// 只有在读写前后两次调用均 clean 且序号相同时，调用方才可断言未发生并发写入提交。
func (s *Store) WriteSync() (uint64, bool) {
	s.syncMu.Lock()
	seq := s.writeSeq
	clean := s.inFlightWrites == 0
	s.syncMu.Unlock()
	return seq, clean
}

func (s *Store) beginWriteSync() func(committed bool) {
	s.syncMu.Lock()
	s.inFlightWrites++
	s.syncMu.Unlock()
	done := false
	return func(committed bool) {
		if done {
			return
		}
		done = true
		s.syncMu.Lock()
		if committed {
			s.writeSeq++
		}
		s.inFlightWrites--
		s.syncMu.Unlock()
	}
}

func (s *Store) bumpWriteSeq() {
	s.syncMu.Lock()
	s.writeSeq++
	s.syncMu.Unlock()
}

// Open 打开（必要时创建）catalog.db。
func Open(path string) (*Store, error) {
	memory := isMemoryPath(path)
	dsn := ""
	if memory {
		name := fmt.Sprintf("vfast-memory-%d", memoryStoreCounter.Add(1))
		dsn = fmt.Sprintf("file:%s?mode=memory&cache=shared&%s", name, writePragmas)
	} else {
		dsn = fmt.Sprintf("file:%s?%s", path, writePragmas)
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open catalog: %w", err)
	}
	// SQLite 单写者模型：主连接只保留一个写者。
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping catalog: %w", err)
	}
	store := &Store{db: db, readDB: db}
	if memory {
		return store, nil
	}

	readConns := runtime.NumCPU()
	if readConns < 2 {
		readConns = 2
	}
	if readConns > maxReadConnsCap {
		readConns = maxReadConnsCap
	}
	readDB, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=ro&%s", path, readPragmas))
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("open catalog read pool: %w", err)
	}
	readDB.SetMaxOpenConns(readConns)
	readDB.SetMaxIdleConns(readConns)
	if err := readDB.Ping(); err != nil {
		readDB.Close()
		db.Close()
		return nil, fmt.Errorf("ping catalog read pool: %w", err)
	}
	store.readDB = readDB
	return store, nil
}

// isMemoryPath 判断是否为 SQLite 内存数据库。
func isMemoryPath(path string) bool {
	trimmed := strings.TrimSpace(path)
	return trimmed == ":memory:" ||
		strings.HasPrefix(trimmed, "file::memory:") ||
		strings.Contains(trimmed, "mode=memory")
}

// reader 返回纯读取路径使用的只读连接池。
func (s *Store) reader() *sql.DB {
	if s.readDB != nil {
		return s.readDB
	}
	return s.db
}

// Close 关闭读写两个连接池。
func (s *Store) Close() error {
	var readErr error
	if s.readDB != nil && s.readDB != s.db {
		readErr = s.readDB.Close()
	}
	return errors.Join(readErr, s.db.Close())
}

// DB 暴露底层句柄，供迁移与运维使用。
func (s *Store) DB() *sql.DB { return s.db }

// Migrate 建立或升级表结构。结构是幂等的，可以重复执行。
func (s *Store) Migrate(ctx context.Context) error {
	if err := s.dropUniquePeopleNameIndex(ctx); err != nil {
		return fmt.Errorf("migrate people index: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if err := s.ensureColumn(ctx, "plan_steps", "maintenance", "TEXT"); err != nil {
		return fmt.Errorf("migrate file maintenance steps: %w", err)
	}
	if err := s.ensureColumn(ctx, "media_sources", "bitrate", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate media_sources: %w", err)
	}
	if err := s.ensureColumn(ctx, "media_sources", "runtime_ticks", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate media source duration: %w", err)
	}
	if err := s.ensureColumn(ctx, "items", "sidecar_state", "TEXT"); err != nil {
		return fmt.Errorf("migrate sidecar state: %w", err)
	}
	if err := s.ensureColumn(ctx, "items", "media_mtime_ns", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate video modification time: %w", err)
	}
	if err := s.ensureColumn(ctx, "items", "change_revision", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return fmt.Errorf("migrate item revisions: %w", err)
	}
	if err := s.ensureColumn(ctx, "people", "tags", "TEXT"); err != nil {
		return fmt.Errorf("migrate person tags: %w", err)
	}
	if err := s.ensureColumn(ctx, "people", "provider_ids", "TEXT"); err != nil {
		return fmt.Errorf("migrate person provider ids: %w", err)
	}
	if err := s.ensureTVColumns(ctx); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE items SET change_revision = rowid WHERE change_revision = 0`); err != nil {
		return fmt.Errorf("seed item revisions: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `
UPDATE change_state SET value = MAX(value, COALESCE((SELECT MAX(change_revision) FROM items), 0))
WHERE id = 1`); err != nil {
		return fmt.Errorf("seed change state: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`CREATE INDEX IF NOT EXISTS idx_items_change_revision ON items(change_revision)`); err != nil {
		return fmt.Errorf("migrate item revision index: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(1, ?)`,
		time.Now().Unix()); err != nil {
		return fmt.Errorf("record migration: %w", err)
	}
	s.bumpWriteSeq()
	return nil
}

func (s *Store) dropUniquePeopleNameIndex(ctx context.Context) error {
	var idxSQL string
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE((SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'idx_people_name'), '')`).
		Scan(&idxSQL)
	if err != nil {
		return err
	}
	if strings.Contains(strings.ToUpper(idxSQL), "UNIQUE") {
		_, err = s.db.ExecContext(ctx, `DROP INDEX IF EXISTS idx_people_name`)
		return err
	}
	return nil
}

func (s *Store) ensureColumn(ctx context.Context, table, column, spec string) error {
	rows, err := s.db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, kind string
		var notNull, pk int
		var defValue sql.NullString
		if err := rows.Scan(&cid, &name, &kind, &notNull, &defValue, &pk); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `ALTER TABLE `+table+` ADD COLUMN `+column+` `+spec)
	return err
}

// ItemState 是库内已存在条目的扫描侧状态，用于增量判断。
type ItemState struct {
	Fingerprint   string
	MediaMtimeNS  int64
	UpdatedAt     int64
	DateCreated   string
	Path          string
	NFOPath       string
	SidecarState  string
	SeriesID      string
	SeasonNumber  *int
	EpisodeNumber *int
	Type          string
}

// LibraryState 返回某个库内所有条目的指纹与更新时间。
func (s *Store) LibraryState(ctx context.Context, libraryID string) (map[string]ItemState, error) {
	rows, err := s.reader().QueryContext(ctx,
		`SELECT id, fingerprint, media_mtime_ns, updated_at, COALESCE(date_created, ''),
		        path, COALESCE(nfo_path, ''), COALESCE(sidecar_state, ''),
		        series_id, season_number, episode_number, type
		 FROM items WHERE library_id = ?`, libraryID)
	if err != nil {
		return nil, fmt.Errorf("query library state: %w", err)
	}
	defer rows.Close()
	state := make(map[string]ItemState)
	for rows.Next() {
		var id string
		var item ItemState
		if err := rows.Scan(&id, &item.Fingerprint, &item.MediaMtimeNS, &item.UpdatedAt, &item.DateCreated,
			&item.Path, &item.NFOPath, &item.SidecarState,
			&item.SeriesID, &item.SeasonNumber, &item.EpisodeNumber, &item.Type); err != nil {
			return nil, fmt.Errorf("scan library state: %w", err)
		}
		state[id] = item
	}
	return state, rows.Err()
}

// UpdateSidecarStates records the emitted sidecar stat cache without changing
// item content or its change revision.
func (s *Store) UpdateSidecarStates(ctx context.Context, states map[string]string) error {
	if len(states) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin sidecar state update: %w", err)
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `UPDATE items SET sidecar_state = ? WHERE id = ?`)
	if err != nil {
		return fmt.Errorf("prepare sidecar state update: %w", err)
	}
	defer stmt.Close()
	for id, state := range states {
		if _, err := stmt.ExecContext(ctx, state, id); err != nil {
			return fmt.Errorf("update sidecar state for %s: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit sidecar state update: %w", err)
	}
	return nil
}

// UpdateDateCreated 修正已有条目的文件创建时间，不改变内容修订号。
// 用于从旧版把文件修改时间误写为创建时间的数据。
func (s *Store) UpdateDateCreated(ctx context.Context, values map[string]string) error {
	if len(values) == 0 {
		return nil
	}
	endSync := s.beginWriteSync()
	committed := false
	defer func() { endSync(committed) }()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin date created update: %w", err)
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `UPDATE items SET date_created = ? WHERE id = ?`)
	if err != nil {
		return fmt.Errorf("prepare date created update: %w", err)
	}
	defer stmt.Close()
	for id, value := range values {
		if _, err := stmt.ExecContext(ctx, value, id); err != nil {
			return fmt.Errorf("update date created for %s: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	return nil
}

var itemChildTables = []string{
	"item_genres", "item_tags", "item_studios", "item_people",
	"images", "media_streams", "media_sources",
}

var itemDeleteTables = []string{
	"item_genres", "item_tags", "item_studios", "item_people",
	"images", "media_streams", "media_sources", "item_aliases", "identity_merges",
}

type upsertStmts struct {
	item        *sql.Stmt
	clearChild  []*sql.Stmt
	genre       *sql.Stmt
	tag         *sql.Stmt
	studio      *sql.Stmt
	person      *sql.Stmt
	itemPerson  *sql.Stmt
	image       *sql.Stmt
	mediaSource *sql.Stmt
	mediaStream *sql.Stmt
}

func prepareUpsertStmts(ctx context.Context, tx *sql.Tx) (*upsertStmts, error) {
	s := &upsertStmts{clearChild: make([]*sql.Stmt, len(itemChildTables))}
	specs := []struct {
		target **sql.Stmt
		label  string
		query  string
	}{
		{&s.item, "upsert item", `
INSERT INTO items (
  id, library_id, root_path, type, name, original_title, sort_name, overview,
  production_year, premiere_date, community_rating, official_rating,
  runtime_ticks, container, size_bytes, path, folder, date_created, date_modified,
  nfo_path, series, collection_type, provider_ids, tags, fingerprint, change_revision, updated_at,
  series_id, season_id, season_number, episode_number, media_mtime_ns
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
  library_id=excluded.library_id, root_path=excluded.root_path, type=excluded.type,
  name=excluded.name, original_title=excluded.original_title, sort_name=excluded.sort_name,
  overview=excluded.overview, production_year=excluded.production_year,
  premiere_date=excluded.premiere_date, community_rating=excluded.community_rating,
  official_rating=excluded.official_rating, runtime_ticks=excluded.runtime_ticks,
  container=excluded.container, size_bytes=excluded.size_bytes, path=excluded.path,
  folder=excluded.folder, date_created=excluded.date_created, date_modified=excluded.date_modified,
  nfo_path=excluded.nfo_path, series=excluded.series, collection_type=excluded.collection_type,
  provider_ids=excluded.provider_ids, tags=excluded.tags, fingerprint=excluded.fingerprint,
  change_revision=excluded.change_revision, sidecar_state=NULL, updated_at=excluded.updated_at,
  series_id=excluded.series_id, season_id=excluded.season_id,
  season_number=excluded.season_number, episode_number=excluded.episode_number,
  media_mtime_ns=excluded.media_mtime_ns`},
		{&s.genre, "insert genre", `INSERT OR IGNORE INTO item_genres(item_id, genre) VALUES(?,?)`},
		{&s.tag, "insert tag", `INSERT OR IGNORE INTO item_tags(item_id, tag) VALUES(?,?)`},
		{&s.studio, "insert studio", `INSERT OR IGNORE INTO item_studios(item_id, studio) VALUES(?,?)`},
		{&s.person, "upsert person", `
INSERT INTO people(id, name, updated_at) VALUES(?,?,?)
ON CONFLICT(id) DO UPDATE SET name=excluded.name`},
		{&s.itemPerson, "insert item person", `
INSERT OR REPLACE INTO item_people(item_id, person_id, type, role, sort_order)
VALUES(?,?,?,?,?)`},
		{&s.image, "insert image", `
INSERT OR REPLACE INTO images(item_id, image_type, idx, path, size_bytes, mtime_ns, width, height, etag, source)
VALUES(?,?,?,?,?,?,?,?,?,?)`},
		{&s.mediaSource, "insert media source", `
INSERT OR REPLACE INTO media_sources(id, item_id, name, container, size, bitrate, path, runtime_ticks)
VALUES(?,?,?,?,?,?,?,?)`},
		{&s.mediaStream, "insert media stream", `
INSERT OR REPLACE INTO media_streams(
  item_id, source_id, stream_index, stream_type, codec, language, display_title,
  width, height, channels, bitrate, avg_frame_rate, real_frame_rate,
  external_path, is_external, is_default
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`},
	}
	for _, spec := range specs {
		stmt, err := tx.PrepareContext(ctx, spec.query)
		if err != nil {
			s.close()
			return nil, fmt.Errorf("prepare %s: %w", spec.label, err)
		}
		*spec.target = stmt
	}
	for idx, table := range itemChildTables {
		stmt, err := tx.PrepareContext(ctx, `DELETE FROM `+table+` WHERE item_id = ?`)
		if err != nil {
			s.close()
			return nil, fmt.Errorf("prepare clear %s: %w", table, err)
		}
		s.clearChild[idx] = stmt
	}
	return s, nil
}

func (s *upsertStmts) close() {
	for _, stmt := range append([]*sql.Stmt{s.item, s.genre, s.tag, s.studio, s.person, s.itemPerson, s.image, s.mediaSource, s.mediaStream}, s.clearChild...) {
		if stmt != nil {
			_ = stmt.Close()
		}
	}
}

// UpsertItems 在一个事务内写入条目及其关联数据。
//
// 条目的子表（类型、标签、工作室、人物关联、图片、媒体源）采用
// "先删后插"策略，保证与内存中的模型严格一致。
func (s *Store) UpsertItems(ctx context.Context, items []model.Item) error {
	if len(items) == 0 {
		return nil
	}
	endSync := s.beginWriteSync()
	committed := false
	defer func() { endSync(committed) }()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin upsert: %w", err)
	}
	defer tx.Rollback()

	stmts, err := prepareUpsertStmts(ctx, tx)
	if err != nil {
		return err
	}
	defer stmts.close()

	nextRevision, err := reserveChangeRevisions(ctx, tx, int64(len(items)))
	if err != nil {
		return err
	}
	for index := range items {
		items[index].ChangeRevision = nextRevision
		nextRevision++
		item := items[index]
		if err := upsertItemWithStmts(ctx, stmts, item); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	return nil
}

// NextChangeRevisions reserves a contiguous block of item revisions.
func (s *Store) NextChangeRevisions(ctx context.Context, count int) (int64, error) {
	if count <= 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin change revision reservation: %w", err)
	}
	defer tx.Rollback()
	first, err := reserveChangeRevisions(ctx, tx, int64(count))
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit change revision reservation: %w", err)
	}
	return first, nil
}

func reserveChangeRevisions(ctx context.Context, tx *sql.Tx, count int64) (int64, error) {
	if count <= 0 {
		return 0, nil
	}
	var current int64
	err := tx.QueryRowContext(ctx, `SELECT value FROM change_state WHERE id = 1`).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		if _, insertErr := tx.ExecContext(ctx, `INSERT INTO change_state(id, value) VALUES(1, 0)`); insertErr != nil {
			return 0, fmt.Errorf("initialize change state: %w", insertErr)
		}
		current = 0
	} else if err != nil {
		return 0, fmt.Errorf("read change state: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE change_state SET value = ? WHERE id = 1`, current+count); err != nil {
		return 0, fmt.Errorf("reserve change revisions: %w", err)
	}
	return current + 1, nil
}

func upsertItemWithStmts(ctx context.Context, stmts *upsertStmts, item model.Item) error {
	providerIDs, err := json.Marshal(item.ProviderIDs)
	if err != nil {
		return fmt.Errorf("marshal provider ids: %w", err)
	}
	tags, err := json.Marshal(item.Tags)
	if err != nil {
		return fmt.Errorf("marshal tags: %w", err)
	}
	if _, err := stmts.item.ExecContext(ctx,
		item.ID, item.LibraryID, item.RootPath, item.Type, item.Name, item.OriginalTitle,
		item.SortName, item.Overview, item.ProductionYear, item.PremiereDate,
		item.CommunityRating, item.OfficialRating, item.RuntimeTicks, item.Container,
		item.SizeBytes, item.Path, item.Folder, item.DateCreated, item.DateModified,
		item.NFOPath, item.Series, item.CollectionType, string(providerIDs), string(tags),
		item.Fingerprint, item.ChangeRevision, item.UpdatedAt,
		item.SeriesID, item.SeasonID, item.SeasonNumber, item.EpisodeNumber, item.MediaMtimeNS); err != nil {
		return fmt.Errorf("upsert item %s: %w", item.ID, err)
	}

	for idx, stmt := range stmts.clearChild {
		if _, err := stmt.ExecContext(ctx, item.ID); err != nil {
			return fmt.Errorf("clear %s for %s: %w", itemChildTables[idx], item.ID, err)
		}
	}
	for _, spec := range []struct {
		stmt   *sql.Stmt
		label  string
		values []string
	}{
		{stmts.genre, "genre", item.Genres},
		{stmts.tag, "tag", item.Tags},
		{stmts.studio, "studio", item.Studios},
	} {
		for _, v := range spec.values {
			if _, err := spec.stmt.ExecContext(ctx, item.ID, v); err != nil {
				return fmt.Errorf("insert %s: %w", spec.label, err)
			}
		}
	}
	for _, person := range item.People {
		if _, err := stmts.person.ExecContext(ctx, person.PersonID, person.Name, item.UpdatedAt); err != nil {
			return fmt.Errorf("upsert person %s: %w", person.PersonID, err)
		}
		if _, err := stmts.itemPerson.ExecContext(ctx, item.ID, person.PersonID, person.Type, person.Role, person.SortOrder); err != nil {
			return fmt.Errorf("insert item person: %w", err)
		}
	}
	for _, image := range item.Images {
		if _, err := stmts.image.ExecContext(ctx,
			item.ID, image.Type, image.Index, image.Path, image.SizeBytes,
			image.MtimeNS, image.Width, image.Height, image.ETag, image.Source); err != nil {
			return fmt.Errorf("insert image: %w", err)
		}
	}
	for _, source := range item.Sources {
		if _, err := stmts.mediaSource.ExecContext(ctx,
			source.ID, item.ID, source.Name, source.Container, source.Size, source.Bitrate, source.Path, source.RuntimeTicks); err != nil {
			return fmt.Errorf("insert media source: %w", err)
		}
		for _, stream := range source.Streams {
			if _, err := stmts.mediaStream.ExecContext(ctx,
				item.ID, source.ID, stream.Index, stream.Type, stream.Codec, stream.Language,
				stream.DisplayTitle, stream.Width, stream.Height, stream.Channels, stream.Bitrate,
				stream.AverageFrameRate, stream.RealFrameRate, stream.ExternalPath,
				boolInt(stream.IsExternal), boolInt(stream.IsDefault)); err != nil {
				return fmt.Errorf("insert media stream: %w", err)
			}
		}
	}
	return nil
}

// DeleteItems 删除条目及其全部关联数据。
func (s *Store) DeleteItems(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	endSync := s.beginWriteSync()
	committed := false
	defer func() { endSync(committed) }()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete: %w", err)
	}
	defer tx.Rollback()
	if err := deleteItemsTx(ctx, tx, ids); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	return nil
}

// UpsertPerson updates a normalized person without touching item relations.
func (s *Store) UpsertPerson(ctx context.Context, person model.Person) error {
	tags, err := json.Marshal(person.Tags)
	if err != nil {
		return fmt.Errorf("marshal person tags: %w", err)
	}
	providerIDs, err := json.Marshal(person.ProviderIDs)
	if err != nil {
		return fmt.Errorf("marshal person provider ids: %w", err)
	}
	endSync := s.beginWriteSync()
	committed := false
	defer func() { endSync(committed) }()

	_, err = s.db.ExecContext(ctx, `
INSERT INTO people(id, name, original_name, overview, birth_date, gender, folder, image_path, tags, provider_ids, updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
  name=excluded.name, original_name=excluded.original_name, overview=excluded.overview,
  birth_date=excluded.birth_date, gender=excluded.gender, folder=excluded.folder,
  image_path=excluded.image_path, tags=excluded.tags, provider_ids=excluded.provider_ids,
  updated_at=excluded.updated_at`,
		person.ID, person.Name, person.OriginalName, person.Overview, person.BirthDate,
		person.Gender, person.Folder, person.ImagePath, string(tags), string(providerIDs), person.UpdatedAt)
	if err != nil {
		return fmt.Errorf("upsert person %s: %w", person.ID, err)
	}
	committed = true
	return nil
}

// deleteItemsTx 在调用方事务内删除条目及其关联数据。
func deleteItemsTx(ctx context.Context, tx *sql.Tx, ids []string) error {
	childStmts := make([]*sql.Stmt, len(itemDeleteTables))
	closeAll := func(main *sql.Stmt) {
		if main != nil {
			_ = main.Close()
		}
		for _, s := range childStmts {
			if s != nil {
				_ = s.Close()
			}
		}
	}
	for idx, table := range itemDeleteTables {
		s, err := tx.PrepareContext(ctx, `DELETE FROM `+table+` WHERE item_id = ?`)
		if err != nil {
			closeAll(nil)
			return fmt.Errorf("prepare clear %s: %w", table, err)
		}
		childStmts[idx] = s
	}
	stmt, err := tx.PrepareContext(ctx, `DELETE FROM items WHERE id = ?`)
	if err != nil {
		closeAll(nil)
		return fmt.Errorf("prepare delete: %w", err)
	}
	defer closeAll(stmt)
	for _, id := range ids {
		for idx, childStmt := range childStmts {
			if _, err := childStmt.ExecContext(ctx, id); err != nil {
				return fmt.Errorf("clear %s for %s: %w", itemDeleteTables[idx], id, err)
			}
		}
		if _, err := stmt.ExecContext(ctx, id); err != nil {
			return fmt.Errorf("delete item %s: %w", id, err)
		}
	}
	return nil
}

// DeleteLibrary 删除媒体库及其全部派生数据。
//
// catalog.db 只保存派生索引，删除后不会触碰磁盘上的媒体文件。调用方必须
// 先阻止新的扫描，再持久化移除媒体库配置。
func (s *Store) DeleteLibrary(ctx context.Context, libraryID string) ([]string, error) {
	if libraryID == "" {
		return nil, errors.New("library id is empty")
	}
	endSync := s.beginWriteSync()
	committed := false
	defer func() { endSync(committed) }()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin library delete: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `SELECT id FROM items WHERE library_id = ? ORDER BY id`, libraryID)
	if err != nil {
		return nil, fmt.Errorf("query library items: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan library item: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("read library items: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close library items: %w", err)
	}

	statements := []struct {
		query string
		args  []any
	}{
		{`DELETE FROM operations WHERE plan_id IN (SELECT id FROM plans WHERE library_id = ?)`, []any{libraryID}},
		{`DELETE FROM operations WHERE item_id IN (SELECT id FROM items WHERE library_id = ?)`, []any{libraryID}},
		{`DELETE FROM plan_steps WHERE plan_id IN (SELECT id FROM plans WHERE library_id = ?)`, []any{libraryID}},
		{`DELETE FROM plans WHERE library_id = ?`, []any{libraryID}},
		{`DELETE FROM scan_runs WHERE library_id = ?`, []any{libraryID}},
		{`DELETE FROM library_roots WHERE library_id = ?`, []any{libraryID}},
		{`DELETE FROM libraries WHERE id = ?`, []any{libraryID}},
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement.query, statement.args...); err != nil {
			return nil, fmt.Errorf("delete library data: %w", err)
		}
	}
	if err := deleteItemsTx(ctx, tx, ids); err != nil {
		return nil, err
	}
	for _, query := range []string{
		`DELETE FROM person_images WHERE NOT EXISTS (
			SELECT 1 FROM item_people WHERE item_people.person_id = person_images.person_id
		)`,
		`DELETE FROM people WHERE NOT EXISTS (
			SELECT 1 FROM item_people WHERE item_people.person_id = people.id
		)`,
	} {
		if _, err := tx.ExecContext(ctx, query); err != nil {
			return nil, fmt.Errorf("delete orphan people: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit library delete: %w", err)
	}
	committed = true
	return ids, nil
}

// Snapshot 是一次全量读取的结果。
type Snapshot struct {
	Items  []model.Item
	People []model.Person
}

// ChangePage 是变更游标接口的一致读快照。
type ChangePage struct {
	Items        []model.Item
	NextRevision int64
}

// queryer 是快照读取可用的查询接口，便于在同一读事务内复用。
type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// LoadSnapshot 读取全部条目与人物，供构建内存索引。
func (s *Store) LoadSnapshot(ctx context.Context) (Snapshot, error) {
	snapshot, _, err := s.loadSnapshot(ctx, false)
	return snapshot, err
}

// LoadSnapshotWithRevision 在同一只读事务内读取全量快照与 change_state 当前水位。
func (s *Store) LoadSnapshotWithRevision(ctx context.Context) (Snapshot, int64, error) {
	return s.loadSnapshot(ctx, true)
}

func (s *Store) loadSnapshot(ctx context.Context, withRevision bool) (Snapshot, int64, error) {
	tx, err := s.reader().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Snapshot{}, 0, fmt.Errorf("begin snapshot: %w", err)
	}
	defer tx.Rollback()

	var revision int64
	if withRevision {
		revision, err = readChangeState(ctx, tx)
		if err != nil {
			return Snapshot{}, 0, err
		}
	}
	items, err := s.loadItems(ctx, tx)
	if err != nil {
		return Snapshot{}, 0, err
	}
	people, err := s.loadPeople(ctx, tx)
	if err != nil {
		return Snapshot{}, 0, err
	}
	if err := s.attachRelations(ctx, tx, items); err != nil {
		return Snapshot{}, 0, err
	}
	if err := tx.Commit(); err != nil {
		return Snapshot{}, 0, fmt.Errorf("commit snapshot: %w", err)
	}
	return Snapshot{Items: items, People: people}, revision, nil
}

// ChangeStateRevision 返回当前 change_state 提交水位（缺失时回退 items 最大修订号）。
func (s *Store) ChangeStateRevision(ctx context.Context) (int64, error) {
	return readChangeState(ctx, s.reader())
}

func readChangeState(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (int64, error) {
	var nextRevision int64
	if err := db.QueryRowContext(ctx, `SELECT value FROM change_state WHERE id = 1`).Scan(&nextRevision); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, fmt.Errorf("read change state: %w", err)
		}
		if err := db.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(change_revision), 0) FROM items`).Scan(&nextRevision); err != nil {
			return 0, fmt.Errorf("derive change state: %w", err)
		}
	}
	return nextRevision, nil
}

// Changes 在同一个只读事务内读取增量条目与已提交的 revision 水位。
//
// afterRevision 非 nil 时按 change_revision 精确取增量；否则按 since 的
// Unix 秒包含式语义返回，兼容旧客户端。NextRevision 始终来自 change_state，
// 不依赖内存索引是否已经发布对应条目，因此并发写入不会导致游标倒退或漏项。
func (s *Store) Changes(ctx context.Context, afterRevision *int64, since int64) (ChangePage, error) {
	tx, err := s.reader().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ChangePage{}, fmt.Errorf("begin changes snapshot: %w", err)
	}
	defer tx.Rollback()

	nextRevision, err := readChangeState(ctx, tx)
	if err != nil {
		return ChangePage{}, err
	}
	if afterRevision != nil && *afterRevision >= nextRevision {
		if err := tx.Commit(); err != nil {
			return ChangePage{}, fmt.Errorf("commit changes snapshot: %w", err)
		}
		return ChangePage{Items: []model.Item{}, NextRevision: nextRevision}, nil
	}

	var items []model.Item
	if afterRevision != nil {
		items, err = s.loadItemsQuery(ctx, tx, `
			WHERE change_revision > ? AND change_revision <= ?
			ORDER BY change_revision ASC, id ASC`, *afterRevision, nextRevision)
	} else {
		items, err = s.loadItemsQuery(ctx, tx, `
			WHERE updated_at >= ?
			ORDER BY updated_at ASC, id ASC`, since)
	}
	if err != nil {
		return ChangePage{}, err
	}
	if len(items) > fullRelationAttachThreshold {
		err = s.attachRelations(ctx, tx, items)
	} else if len(items) > 0 {
		err = s.attachRelationsForItems(ctx, tx, items)
	}
	if err != nil {
		return ChangePage{}, err
	}
	if len(items) == 0 {
		items = []model.Item{}
	}
	if err := tx.Commit(); err != nil {
		return ChangePage{}, fmt.Errorf("commit changes snapshot: %w", err)
	}
	return ChangePage{Items: items, NextRevision: nextRevision}, nil
}

// loadItems 读取 items 表并处理可空字段，不加载关联子表。
func (s *Store) loadItems(ctx context.Context, db queryer) ([]model.Item, error) {
	return s.loadItemsQuery(ctx, db, "")
}

func (s *Store) loadItemsQuery(ctx context.Context, db queryer, suffix string, args ...any) ([]model.Item, error) {
	rows, err := db.QueryContext(ctx, `
SELECT id, library_id, root_path, type, name, original_title, sort_name, overview,
       production_year, premiere_date, community_rating, official_rating,
       runtime_ticks, container, size_bytes, path, folder, date_created, date_modified,
       nfo_path, series, collection_type, provider_ids, tags, fingerprint, change_revision, updated_at,
       series_id, season_id, season_number, episode_number, media_mtime_ns
FROM items`+suffix, args...)
	if err != nil {
		return nil, fmt.Errorf("query items: %w", err)
	}
	defer rows.Close()

	var items []model.Item
	for rows.Next() {
		var item model.Item
		var originalTitle, sortName, overview, premiereDate, officialRating sql.NullString
		var productionYear, runtimeTicks, sizeBytes sql.NullInt64
		var communityRating sql.NullFloat64
		var providerIDs, tags sql.NullString
		if err := rows.Scan(&item.ID, &item.LibraryID, &item.RootPath, &item.Type, &item.Name,
			&originalTitle, &sortName, &overview, &productionYear, &premiereDate,
			&communityRating, &officialRating, &runtimeTicks, &item.Container, &sizeBytes,
			&item.Path, &item.Folder, &item.DateCreated, &item.DateModified,
			&item.NFOPath, &item.Series, &item.CollectionType, &providerIDs, &tags,
			&item.Fingerprint, &item.ChangeRevision, &item.UpdatedAt,
			&item.SeriesID, &item.SeasonID, &item.SeasonNumber, &item.EpisodeNumber, &item.MediaMtimeNS); err != nil {
			return nil, fmt.Errorf("scan item: %w", err)
		}
		item.OriginalTitle = originalTitle.String
		item.SortName = sortName.String
		item.Overview = overview.String
		item.PremiereDate = premiereDate.String
		item.OfficialRating = officialRating.String
		item.ProductionYear = int(productionYear.Int64)
		item.RuntimeTicks = runtimeTicks.Int64
		item.SizeBytes = sizeBytes.Int64
		item.CommunityRating = communityRating.Float64
		if providerIDs.Valid && providerIDs.String != "" {
			_ = json.Unmarshal([]byte(providerIDs.String), &item.ProviderIDs)
		}
		if tags.Valid && tags.String != "" {
			_ = json.Unmarshal([]byte(tags.String), &item.Tags)
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// loadPeople 读取 people 表并处理可空字段。
func (s *Store) loadPeople(ctx context.Context, db queryer) ([]model.Person, error) {
	rows, err := db.QueryContext(ctx, `
SELECT id, name, original_name, overview, birth_date, gender, folder, image_path, tags, provider_ids, updated_at
FROM people`)
	if err != nil {
		return nil, fmt.Errorf("query people: %w", err)
	}
	defer rows.Close()

	var people []model.Person
	for rows.Next() {
		var person model.Person
		var originalName, overview, birthDate, gender, folder, imagePath, tags, providerIDs sql.NullString
		if err := rows.Scan(&person.ID, &person.Name, &originalName, &overview, &birthDate,
			&gender, &folder, &imagePath, &tags, &providerIDs, &person.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan person: %w", err)
		}
		person.OriginalName = originalName.String
		person.Overview = overview.String
		person.BirthDate = birthDate.String
		person.Gender = gender.String
		person.Folder = folder.String
		person.ImagePath = imagePath.String
		if tags.Valid && tags.String != "" {
			_ = json.Unmarshal([]byte(tags.String), &person.Tags)
		}
		if providerIDs.Valid && providerIDs.String != "" {
			_ = json.Unmarshal([]byte(providerIDs.String), &person.ProviderIDs)
		}
		people = append(people, person)
	}
	return people, rows.Err()
}

// attachRelations 把类型标签、标签、工作室、人物、图片与媒体源挂回条目。
//
// items.tags 是写入时冗余副本，这里先清空，避免与 item_tags 重复。
func (s *Store) attachRelations(ctx context.Context, db queryer, items []model.Item) error {
	return s.attachRelationsWithFilter(ctx, db, items, nil)
}

type itemRelationFilter struct {
	where string
	args  []any
}

func newItemRelationFilter(ids []string) *itemRelationFilter {
	if len(ids) == 0 {
		return nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	return &itemRelationFilter{where: strings.Join(placeholders, ","), args: args}
}

// attachRelationsForItems 为变更接口的小结果集读取关联数据，避免扫描全部子表。
func (s *Store) attachRelationsForItems(ctx context.Context, db queryer, items []model.Item) error {
	const chunkSize = 400
	for start := 0; start < len(items); start += chunkSize {
		end := min(start+chunkSize, len(items))
		chunk := items[start:end]
		ids := make([]string, len(chunk))
		for i := range chunk {
			ids[i] = chunk[i].ID
		}
		if err := s.attachRelationsWithFilter(ctx, db, chunk, newItemRelationFilter(ids)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) attachRelationsWithFilter(ctx context.Context, db queryer, items []model.Item, filter *itemRelationFilter) error {
	byID := make(map[string]*model.Item, len(items))
	for i := range items {
		byID[items[i].ID] = &items[i]
		// items.tags 是写入时的冗余副本；关联表 item_tags 才是权威来源，
		// 先清空避免同一标签被加载两次。
		items[i].Tags = nil
	}

	clause := func(column string) (string, []any) {
		if filter == nil {
			return "", nil
		}
		return " WHERE " + column + " IN (" + filter.where + ")", filter.args
	}
	genreWhere, genreArgs := clause("item_id")
	if err := scanChildArgs(ctx, db, `SELECT item_id, genre FROM item_genres`+genreWhere, genreArgs, func(itemID, value string) {
		if item, ok := byID[itemID]; ok {
			item.Genres = append(item.Genres, value)
		}
	}); err != nil {
		return err
	}
	studioWhere, studioArgs := clause("item_id")
	if err := scanChildArgs(ctx, db, `SELECT item_id, studio FROM item_studios`+studioWhere, studioArgs, func(itemID, value string) {
		if item, ok := byID[itemID]; ok {
			item.Studios = append(item.Studios, value)
		}
	}); err != nil {
		return err
	}
	tagWhere, tagArgs := clause("item_id")
	if err := scanChildArgs(ctx, db, `SELECT item_id, tag FROM item_tags`+tagWhere, tagArgs, func(itemID, value string) {
		if item, ok := byID[itemID]; ok {
			item.Tags = append(item.Tags, value)
		}
	}); err != nil {
		return err
	}

	peopleWhere, peopleArgs := clause("p.item_id")
	peopleRows, err := db.QueryContext(ctx, `
SELECT p.item_id, p.person_id, p.type, p.role, p.sort_order, COALESCE(pe.name, '')
FROM item_people p LEFT JOIN people pe ON pe.id = p.person_id`+peopleWhere, peopleArgs...)
	if err != nil {
		return fmt.Errorf("query item people: %w", err)
	}
	defer peopleRows.Close()
	for peopleRows.Next() {
		var itemID string
		var person model.ItemPerson
		if err := peopleRows.Scan(&itemID, &person.PersonID, &person.Type, &person.Role,
			&person.SortOrder, &person.Name); err != nil {
			return fmt.Errorf("scan item people: %w", err)
		}
		if item, ok := byID[itemID]; ok {
			item.People = append(item.People, person)
		}
	}

	imageWhere, imageArgs := clause("item_id")
	imageRows, err := db.QueryContext(ctx, `
SELECT item_id, image_type, idx, path, size_bytes, mtime_ns, width, height, etag, COALESCE(source,'')
FROM images`+imageWhere, imageArgs...)
	if err != nil {
		return fmt.Errorf("query images: %w", err)
	}
	defer imageRows.Close()
	for imageRows.Next() {
		var image model.Image
		if err := imageRows.Scan(&image.ItemID, &image.Type, &image.Index, &image.Path,
			&image.SizeBytes, &image.MtimeNS, &image.Width, &image.Height, &image.ETag, &image.Source); err != nil {
			return fmt.Errorf("scan images: %w", err)
		}
		if item, ok := byID[image.ItemID]; ok {
			item.Images = append(item.Images, image)
		}
	}

	sourceWhere, sourceArgs := clause("item_id")
	sourceRows, err := db.QueryContext(ctx, `SELECT id, item_id, name, container, size, COALESCE(bitrate, 0), path, runtime_ticks FROM media_sources`+sourceWhere+` ORDER BY path, id`, sourceArgs...)
	if err != nil {
		return fmt.Errorf("query media sources: %w", err)
	}
	defer sourceRows.Close()
	for sourceRows.Next() {
		var source model.MediaSource
		if err := sourceRows.Scan(&source.ID, &source.ItemID, &source.Name,
			&source.Container, &source.Size, &source.Bitrate, &source.Path, &source.RuntimeTicks); err != nil {
			return fmt.Errorf("scan media sources: %w", err)
		}
		if item, ok := byID[source.ItemID]; ok {
			item.Sources = append(item.Sources, source)
		}
	}
	if err := sourceRows.Err(); err != nil {
		return fmt.Errorf("read media sources: %w", err)
	}
	sourceByID := make(map[string]*model.MediaSource)
	for _, item := range byID {
		for offset, source := range item.Sources {
			if source.Path == item.Path {
				copy(item.Sources[1:offset+1], item.Sources[:offset])
				item.Sources[0] = source
				break
			}
		}
		for offset := range item.Sources {
			source := &item.Sources[offset]
			sourceByID[source.ID] = source
		}
	}

	streamWhere, streamArgs := clause("item_id")
	streamRows, err := db.QueryContext(ctx, `
SELECT item_id, source_id, stream_index, stream_type, COALESCE(codec,''), COALESCE(language,''),
       COALESCE(display_title,''), width, height, channels, bitrate, avg_frame_rate, real_frame_rate,
       COALESCE(external_path,''), is_external, is_default
FROM media_streams`+streamWhere+` ORDER BY item_id, source_id, stream_index`, streamArgs...)
	if err != nil {
		return fmt.Errorf("query media streams: %w", err)
	}
	defer streamRows.Close()
	for streamRows.Next() {
		var stream model.MediaStream
		var isExt, isDef int
		if err := streamRows.Scan(&stream.ItemID, &stream.SourceID, &stream.Index, &stream.Type,
			&stream.Codec, &stream.Language, &stream.DisplayTitle, &stream.Width, &stream.Height,
			&stream.Channels, &stream.Bitrate, &stream.AverageFrameRate, &stream.RealFrameRate,
			&stream.ExternalPath, &isExt, &isDef); err != nil {
			return fmt.Errorf("scan media streams: %w", err)
		}
		stream.IsExternal = isExt != 0
		stream.IsDefault = isDef != 0
		if source, ok := sourceByID[stream.SourceID]; ok && source.ItemID == stream.ItemID {
			source.Streams = append(source.Streams, stream)
		}
	}
	return streamRows.Err()
}

// scanChild 执行两列查询并把结果逐行回调给调用方。
func scanChild(ctx context.Context, db queryer, query string, fn func(itemID, value string)) error {
	return scanChildArgs(ctx, db, query, nil, fn)
}

func scanChildArgs(ctx context.Context, db queryer, query string, args []any, fn func(itemID, value string)) error {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("query %s: %w", query, err)
	}
	defer rows.Close()
	for rows.Next() {
		var itemID, value string
		if err := rows.Scan(&itemID, &value); err != nil {
			return fmt.Errorf("scan %s: %w", query, err)
		}
		fn(itemID, value)
	}
	return rows.Err()
}

// ScanStats 是一次扫描的统计。
type ScanStats struct {
	Added   int   `json:"added"`
	Updated int   `json:"updated"`
	Removed int   `json:"removed"`
	Skipped int   `json:"skipped"`
	Errors  int   `json:"errors"`
	Elapsed int64 `json:"elapsed_ms"`
}

// RecordScanRun 记录一次扫描的结果。
func (s *Store) RecordScanRun(ctx context.Context, libraryID string, started, finished time.Time, stats ScanStats) error {
	payload, err := json.Marshal(stats)
	if err != nil {
		return fmt.Errorf("marshal stats: %w", err)
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO scan_runs(library_id, started_at, finished_at, stats) VALUES(?,?,?,?)`,
		libraryID, started.Unix(), finished.Unix(), string(payload))
	if err != nil {
		return fmt.Errorf("record scan run: %w", err)
	}
	return nil
}

// LastScanAt 返回最近一次扫描完成的时间。
func (s *Store) LastScanAt(ctx context.Context) (int64, error) {
	var finished sql.NullInt64
	err := s.reader().QueryRowContext(ctx, `SELECT MAX(finished_at) FROM scan_runs`).Scan(&finished)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("query last scan: %w", err)
	}
	return finished.Int64, nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
