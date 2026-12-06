package catalog

// schemaSQL 是 catalog.db 的全部结构。
//
// catalog.db 是纯派生数据：丢失后一次全量扫描即可重建。
// users.db 不在这里，用户数据永远不随重建丢失。
const schemaSQL = `
CREATE TABLE IF NOT EXISTS schema_migrations (
  version INTEGER PRIMARY KEY,
  applied_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS change_state (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  value INTEGER NOT NULL
);
INSERT OR IGNORE INTO change_state(id, value) VALUES(1, 0);

CREATE TABLE IF NOT EXISTS libraries (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  protected_patterns TEXT,
  cleanup_policy TEXT,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS library_roots (
  library_id TEXT NOT NULL,
  path TEXT NOT NULL,
  position INTEGER NOT NULL,
  PRIMARY KEY (library_id, path)
);
CREATE INDEX IF NOT EXISTS idx_library_roots_path ON library_roots(path);

CREATE TABLE IF NOT EXISTS items (
  id TEXT PRIMARY KEY,
  library_id TEXT NOT NULL,
  root_path TEXT NOT NULL,
  type TEXT NOT NULL,
  name TEXT NOT NULL,
  original_title TEXT,
  sort_name TEXT,
  overview TEXT,
  production_year INTEGER,
  premiere_date TEXT,
  community_rating REAL,
  official_rating TEXT,
  runtime_ticks INTEGER,
  container TEXT,
  size_bytes INTEGER,
  media_mtime_ns INTEGER NOT NULL DEFAULT 0,
  path TEXT NOT NULL,
  folder TEXT NOT NULL,
  date_created TEXT,
  date_modified TEXT,
  nfo_path TEXT,
  series TEXT,
  collection_type TEXT,
  provider_ids TEXT,
  tags TEXT,
  fingerprint TEXT NOT NULL,
  sidecar_state TEXT,
  change_revision INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_items_type       ON items(type);
CREATE INDEX IF NOT EXISTS idx_items_lib_type   ON items(library_id, type);
CREATE INDEX IF NOT EXISTS idx_items_root       ON items(root_path);
CREATE INDEX IF NOT EXISTS idx_items_sort       ON items(sort_name);
CREATE INDEX IF NOT EXISTS idx_items_year       ON items(production_year);
CREATE INDEX IF NOT EXISTS idx_items_updated    ON items(updated_at);
CREATE INDEX IF NOT EXISTS idx_items_folder     ON items(folder);

CREATE TABLE IF NOT EXISTS people (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  original_name TEXT,
  overview TEXT,
  birth_date TEXT,
  gender TEXT,
  folder TEXT,
  image_path TEXT,
  tags TEXT,
  provider_ids TEXT,
  updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_people_name ON people(name);

CREATE TABLE IF NOT EXISTS item_people (
  item_id TEXT NOT NULL,
  person_id TEXT NOT NULL,
  type TEXT NOT NULL,
  role TEXT,
  sort_order INTEGER,
  PRIMARY KEY (item_id, person_id, type)
);
CREATE INDEX IF NOT EXISTS idx_item_people_person ON item_people(person_id);

CREATE TABLE IF NOT EXISTS item_genres  (item_id TEXT, genre TEXT, PRIMARY KEY(item_id, genre));
CREATE INDEX IF NOT EXISTS idx_item_genres_genre ON item_genres(genre);
CREATE TABLE IF NOT EXISTS item_tags    (item_id TEXT, tag   TEXT, PRIMARY KEY(item_id, tag));
CREATE INDEX IF NOT EXISTS idx_item_tags_tag     ON item_tags(tag);
CREATE TABLE IF NOT EXISTS item_studios (item_id TEXT, studio TEXT, PRIMARY KEY(item_id, studio));
CREATE INDEX IF NOT EXISTS idx_item_studios_studio ON item_studios(studio);

CREATE TABLE IF NOT EXISTS media_sources (
  id TEXT PRIMARY KEY,
  item_id TEXT NOT NULL,
  name TEXT,
  container TEXT,
  size INTEGER,
  bitrate INTEGER NOT NULL DEFAULT 0,
  runtime_ticks INTEGER NOT NULL DEFAULT 0,
  path TEXT
);
CREATE INDEX IF NOT EXISTS idx_media_sources_item ON media_sources(item_id);

CREATE TABLE IF NOT EXISTS media_streams (
  item_id TEXT NOT NULL,
  source_id TEXT NOT NULL,
  stream_index INTEGER NOT NULL,
  stream_type TEXT NOT NULL,
  codec TEXT,
  language TEXT,
  display_title TEXT,
  width INTEGER NOT NULL DEFAULT 0,
  height INTEGER NOT NULL DEFAULT 0,
  channels INTEGER NOT NULL DEFAULT 0,
  bitrate INTEGER NOT NULL DEFAULT 0,
  avg_frame_rate REAL NOT NULL DEFAULT 0,
  real_frame_rate REAL NOT NULL DEFAULT 0,
  external_path TEXT,
  is_external INTEGER NOT NULL DEFAULT 0,
  is_default INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (item_id, source_id, stream_index)
);
CREATE INDEX IF NOT EXISTS idx_media_streams_item ON media_streams(item_id);

CREATE TABLE IF NOT EXISTS images (
  item_id TEXT,
  image_type TEXT,
  idx INTEGER,
  path TEXT NOT NULL,
  size_bytes INTEGER,
  mtime_ns INTEGER,
  width INTEGER,
  height INTEGER,
  etag TEXT NOT NULL,
  source TEXT,
  PRIMARY KEY(item_id, image_type, idx)
);
CREATE INDEX IF NOT EXISTS idx_images_item ON images(item_id);

CREATE TABLE IF NOT EXISTS person_images (
  person_id TEXT NOT NULL,
  image_type TEXT NOT NULL,
  path TEXT NOT NULL,
  size_bytes INTEGER,
  mtime_ns INTEGER,
  width INTEGER,
  height INTEGER,
  etag TEXT NOT NULL,
  source TEXT,
  is_primary INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(person_id, image_type)
);
CREATE INDEX IF NOT EXISTS idx_person_images_person ON person_images(person_id);

CREATE TABLE IF NOT EXISTS scan_runs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  library_id TEXT,
  started_at INTEGER,
  finished_at INTEGER,
  stats TEXT
);

CREATE TABLE IF NOT EXISTS plans (
  id TEXT PRIMARY KEY,
  library_id TEXT,
  status TEXT NOT NULL,
  summary TEXT,
  created_at INTEGER NOT NULL,
  applied_at INTEGER
);

CREATE TABLE IF NOT EXISTS plan_steps (
  id TEXT PRIMARY KEY,
  plan_id TEXT NOT NULL,
  seq INTEGER NOT NULL,
  kind TEXT NOT NULL,
  item_id TEXT,
  from_path TEXT,
  to_path TEXT,
  state TEXT NOT NULL,
  error TEXT,
  applied_at INTEGER
);
CREATE INDEX IF NOT EXISTS idx_plan_steps_plan ON plan_steps(plan_id, seq);

CREATE TABLE IF NOT EXISTS operations (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  plan_id TEXT,
  kind TEXT NOT NULL,
  item_id TEXT,
  from_path TEXT,
  to_path TEXT,
  actor TEXT,
  result TEXT,
  error TEXT,
  at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_operations_at ON operations(at);
CREATE INDEX IF NOT EXISTS idx_operations_item ON operations(item_id);
CREATE INDEX IF NOT EXISTS idx_operations_plan ON operations(plan_id);

CREATE TABLE IF NOT EXISTS item_aliases (
  alias_id TEXT PRIMARY KEY,
  item_id TEXT NOT NULL,
  reason TEXT NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_item_aliases_item ON item_aliases(item_id);

CREATE TABLE IF NOT EXISTS identity_merges (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  alias_id TEXT NOT NULL,
  item_id TEXT NOT NULL,
  reason TEXT NOT NULL,
  confidence REAL,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_identity_merges_item ON identity_merges(item_id);
`
