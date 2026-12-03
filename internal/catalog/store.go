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
	"time"

	_ "modernc.org/sqlite"

	"vfast/internal/model"
)

// Store 是 catalog.db 的句柄。
type Store struct {
	db *sql.DB
}

// Open 打开（必要时创建）catalog.db。
func Open(path string) (*Store, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open catalog: %w", err)
	}
	// SQLite 单写者模型：限制连接数，避免写锁竞争放大。
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping catalog: %w", err)
	}
	return &Store{db: db}, nil
}

// Close 关闭底层连接。
func (s *Store) Close() error { return s.db.Close() }

// DB 暴露底层句柄，供迁移与运维使用。
func (s *Store) DB() *sql.DB { return s.db }

// Migrate 建立或升级表结构。结构是幂等的，可以重复执行。
func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(1, ?)`,
		time.Now().Unix()); err != nil {
		return fmt.Errorf("record migration: %w", err)
	}
	return nil
}

// ItemState 是库内已存在条目的扫描侧状态，用于增量判断。
type ItemState struct {
	Fingerprint string
	UpdatedAt   int64
}

// LibraryState 返回某个库内所有条目的指纹与更新时间。
func (s *Store) LibraryState(ctx context.Context, libraryID string) (map[string]ItemState, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, fingerprint, updated_at FROM items WHERE library_id = ?`, libraryID)
	if err != nil {
		return nil, fmt.Errorf("query library state: %w", err)
	}
	defer rows.Close()
	state := make(map[string]ItemState)
	for rows.Next() {
		var id, fingerprint string
		var updatedAt int64
		if err := rows.Scan(&id, &fingerprint, &updatedAt); err != nil {
			return nil, fmt.Errorf("scan library state: %w", err)
		}
		state[id] = ItemState{Fingerprint: fingerprint, UpdatedAt: updatedAt}
	}
	return state, rows.Err()
}

// UpsertItems 在一个事务内写入条目及其关联数据。
//
// 条目的子表（类型、标签、工作室、人物关联、图片、媒体源）采用
// "先删后插"策略，保证与内存中的模型严格一致。
func (s *Store) UpsertItems(ctx context.Context, items []model.Item) error {
	if len(items) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin upsert: %w", err)
	}
	defer tx.Rollback()

	for _, item := range items {
		if err := upsertItem(ctx, tx, item); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// upsertItem 在事务内写入条目、人物关联、图片与媒体源。
//
// 子表采用先删后插，保证数据库与传入模型严格一致。
func upsertItem(ctx context.Context, tx *sql.Tx, item model.Item) error {
	providerIDs, err := json.Marshal(item.ProviderIDs)
	if err != nil {
		return fmt.Errorf("marshal provider ids: %w", err)
	}
	tags, err := json.Marshal(item.Tags)
	if err != nil {
		return fmt.Errorf("marshal tags: %w", err)
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO items (
  id, library_id, root_path, type, name, original_title, sort_name, overview,
  production_year, premiere_date, community_rating, official_rating,
  runtime_ticks, container, size_bytes, path, folder, date_created, date_modified,
  nfo_path, series, collection_type, provider_ids, tags, fingerprint, updated_at
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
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
  updated_at=excluded.updated_at`,
		item.ID, item.LibraryID, item.RootPath, item.Type, item.Name, item.OriginalTitle,
		item.SortName, item.Overview, item.ProductionYear, item.PremiereDate,
		item.CommunityRating, item.OfficialRating, item.RuntimeTicks, item.Container,
		item.SizeBytes, item.Path, item.Folder, item.DateCreated, item.DateModified,
		item.NFOPath, item.Series, item.CollectionType, string(providerIDs), string(tags),
		item.Fingerprint, item.UpdatedAt)
	if err != nil {
		return fmt.Errorf("upsert item %s: %w", item.ID, err)
	}

	for _, table := range []string{"item_genres", "item_tags", "item_studios", "item_people", "images", "media_sources"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE item_id = ?`, item.ID); err != nil {
			return fmt.Errorf("clear %s for %s: %w", table, item.ID, err)
		}
	}
	for _, genre := range item.Genres {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO item_genres(item_id, genre) VALUES(?,?)`, item.ID, genre); err != nil {
			return fmt.Errorf("insert genre: %w", err)
		}
	}
	for _, tag := range item.Tags {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO item_tags(item_id, tag) VALUES(?,?)`, item.ID, tag); err != nil {
			return fmt.Errorf("insert tag: %w", err)
		}
	}
	for _, studio := range item.Studios {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO item_studios(item_id, studio) VALUES(?,?)`, item.ID, studio); err != nil {
			return fmt.Errorf("insert studio: %w", err)
		}
	}
	for _, person := range item.People {
		if err := upsertPerson(ctx, tx, person, item.UpdatedAt); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT OR REPLACE INTO item_people(item_id, person_id, type, role, sort_order)
VALUES(?,?,?,?,?)`, item.ID, person.PersonID, person.Type, person.Role, person.SortOrder); err != nil {
			return fmt.Errorf("insert item person: %w", err)
		}
	}
	for _, image := range item.Images {
		if _, err := tx.ExecContext(ctx, `
INSERT OR REPLACE INTO images(item_id, image_type, idx, path, size_bytes, mtime_ns, width, height, etag, source)
VALUES(?,?,?,?,?,?,?,?,?,?)`,
			item.ID, image.Type, image.Index, image.Path, image.SizeBytes,
			image.MtimeNS, image.Width, image.Height, image.ETag, image.Source); err != nil {
			return fmt.Errorf("insert image: %w", err)
		}
	}
	for _, source := range item.Sources {
		if _, err := tx.ExecContext(ctx, `
INSERT OR REPLACE INTO media_sources(id, item_id, name, container, size, path)
VALUES(?,?,?,?,?,?)`,
			source.ID, item.ID, source.Name, source.Container, source.Size, source.Path); err != nil {
			return fmt.Errorf("insert media source: %w", err)
		}
	}
	return nil
}

// upsertPerson 写入或更新人物基础资料；更新时间只用于新插入记录。
func upsertPerson(ctx context.Context, tx *sql.Tx, person model.ItemPerson, updatedAt int64) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO people(id, name, updated_at) VALUES(?,?,?)
ON CONFLICT(id) DO UPDATE SET name=excluded.name`,
		person.PersonID, person.Name, updatedAt)
	if err != nil {
		return fmt.Errorf("upsert person %s: %w", person.PersonID, err)
	}
	return nil
}

// DeleteItems 删除条目及其全部关联数据。
func (s *Store) DeleteItems(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete: %w", err)
	}
	defer tx.Rollback()
	if err := deleteItemsTx(ctx, tx, ids); err != nil {
		return err
	}
	return tx.Commit()
}

// UpsertPerson updates a normalized person without touching item relations.
func (s *Store) UpsertPerson(ctx context.Context, person model.Person) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO people(id, name, original_name, overview, birth_date, gender, folder, image_path, updated_at)
VALUES(?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
  name=excluded.name, original_name=excluded.original_name, overview=excluded.overview,
  birth_date=excluded.birth_date, gender=excluded.gender, folder=excluded.folder,
  image_path=excluded.image_path, updated_at=excluded.updated_at`,
		person.ID, person.Name, person.OriginalName, person.Overview, person.BirthDate,
		person.Gender, person.Folder, person.ImagePath, person.UpdatedAt)
	if err != nil {
		return fmt.Errorf("upsert person %s: %w", person.ID, err)
	}
	return nil
}

// deleteItemsTx 在调用方事务内删除条目及其关联数据。
func deleteItemsTx(ctx context.Context, tx *sql.Tx, ids []string) error {
	stmt, err := tx.PrepareContext(ctx, `DELETE FROM items WHERE id = ?`)
	if err != nil {
		return fmt.Errorf("prepare delete: %w", err)
	}
	defer stmt.Close()
	for _, id := range ids {
		for _, table := range []string{"item_genres", "item_tags", "item_studios", "item_people", "images", "media_sources"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE item_id = ?`, id); err != nil {
				return fmt.Errorf("clear %s for %s: %w", table, id, err)
			}
		}
		for _, table := range []string{"item_aliases", "identity_merges"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE item_id = ?`, id); err != nil {
				return fmt.Errorf("clear %s for %s: %w", table, id, err)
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
	return ids, nil
}

// Snapshot 是一次全量读取的结果。
type Snapshot struct {
	Items  []model.Item
	People []model.Person
}

// LoadSnapshot 读取全部条目与人物，供构建内存索引。
func (s *Store) LoadSnapshot(ctx context.Context) (Snapshot, error) {
	items, err := s.loadItems(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	people, err := s.loadPeople(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	if err := s.attachRelations(ctx, items); err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Items: items, People: people}, nil
}

// loadItems 读取 items 表并处理可空字段，不加载关联子表。
func (s *Store) loadItems(ctx context.Context) ([]model.Item, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, library_id, root_path, type, name, original_title, sort_name, overview,
       production_year, premiere_date, community_rating, official_rating,
       runtime_ticks, container, size_bytes, path, folder, date_created, date_modified,
       nfo_path, series, collection_type, provider_ids, tags, fingerprint, updated_at
FROM items`)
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
			&item.Fingerprint, &item.UpdatedAt); err != nil {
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
func (s *Store) loadPeople(ctx context.Context) ([]model.Person, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, name, original_name, overview, birth_date, gender, folder, image_path, updated_at
FROM people`)
	if err != nil {
		return nil, fmt.Errorf("query people: %w", err)
	}
	defer rows.Close()

	var people []model.Person
	for rows.Next() {
		var person model.Person
		var originalName, overview, birthDate, gender, folder, imagePath sql.NullString
		if err := rows.Scan(&person.ID, &person.Name, &originalName, &overview, &birthDate,
			&gender, &folder, &imagePath, &person.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan person: %w", err)
		}
		person.OriginalName = originalName.String
		person.Overview = overview.String
		person.BirthDate = birthDate.String
		person.Gender = gender.String
		person.Folder = folder.String
		person.ImagePath = imagePath.String
		people = append(people, person)
	}
	return people, rows.Err()
}

// attachRelations 把类型标签、标签、工作室、人物、图片与媒体源挂回条目。
//
// items.tags 是写入时冗余副本，这里先清空，避免与 item_tags 重复。
func (s *Store) attachRelations(ctx context.Context, items []model.Item) error {
	byID := make(map[string]*model.Item, len(items))
	for i := range items {
		byID[items[i].ID] = &items[i]
		// items.tags 是写入时的冗余副本；关联表 item_tags 才是权威来源，
		// 先清空避免同一标签被加载两次。
		items[i].Tags = nil
	}

	if err := scanChild(ctx, s.db, `SELECT item_id, genre FROM item_genres`, func(itemID, value string) {
		if item, ok := byID[itemID]; ok {
			item.Genres = append(item.Genres, value)
		}
	}); err != nil {
		return err
	}
	if err := scanChild(ctx, s.db, `SELECT item_id, studio FROM item_studios`, func(itemID, value string) {
		if item, ok := byID[itemID]; ok {
			item.Studios = append(item.Studios, value)
		}
	}); err != nil {
		return err
	}
	if err := scanChild(ctx, s.db, `SELECT item_id, tag FROM item_tags`, func(itemID, value string) {
		if item, ok := byID[itemID]; ok {
			item.Tags = append(item.Tags, value)
		}
	}); err != nil {
		return err
	}

	peopleRows, err := s.db.QueryContext(ctx, `
SELECT p.item_id, p.person_id, p.type, p.role, p.sort_order, COALESCE(pe.name, '')
FROM item_people p LEFT JOIN people pe ON pe.id = p.person_id`)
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

	imageRows, err := s.db.QueryContext(ctx, `
SELECT item_id, image_type, idx, path, size_bytes, mtime_ns, width, height, etag, COALESCE(source,'')
FROM images`)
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

	sourceRows, err := s.db.QueryContext(ctx, `SELECT id, item_id, name, container, size, path FROM media_sources`)
	if err != nil {
		return fmt.Errorf("query media sources: %w", err)
	}
	defer sourceRows.Close()
	for sourceRows.Next() {
		var source model.MediaSource
		if err := sourceRows.Scan(&source.ID, &source.ItemID, &source.Name,
			&source.Container, &source.Size, &source.Path); err != nil {
			return fmt.Errorf("scan media sources: %w", err)
		}
		if item, ok := byID[source.ItemID]; ok {
			item.Sources = append(item.Sources, source)
		}
	}
	return nil
}

// scanChild 执行两列查询并把结果逐行回调给调用方。
func scanChild(ctx context.Context, db *sql.DB, query string, fn func(itemID, value string)) error {
	rows, err := db.QueryContext(ctx, query)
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
	err := s.db.QueryRowContext(ctx, `SELECT MAX(finished_at) FROM scan_runs`).Scan(&finished)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("query last scan: %w", err)
	}
	return finished.Int64, nil
}
