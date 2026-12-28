-- ebook_sync hub database. All ordering uses hub-issued integers (change_seq,
-- sync_batches.seq, reading_states.received_seq); timestamps are informational.

CREATE TABLE IF NOT EXISTS meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS books (
  book_id          TEXT PRIMARY KEY,
  status           TEXT NOT NULL CHECK (status IN ('active', 'trashed', 'merged')),
  current_rev      INTEGER NOT NULL DEFAULT 0,
  created_at       TEXT NOT NULL,
  updated_at       TEXT NOT NULL,
  origin_path      TEXT,
  merged_into      TEXT,
  renderer_pref    TEXT NOT NULL DEFAULT 'auto' CHECK (renderer_pref IN ('auto', 'epub')),
  push_policy      TEXT,
  user_hold        TEXT,
  metadata_push    INTEGER NOT NULL DEFAULT 0,
  force_rev        INTEGER,
  title            TEXT NOT NULL DEFAULT '',
  sort_title       TEXT NOT NULL DEFAULT '',
  authors          TEXT NOT NULL DEFAULT '',
  trashed_at       TEXT,
  restorable_until TEXT
);
CREATE INDEX IF NOT EXISTS books_origin ON books(origin_path);

CREATE TABLE IF NOT EXISTS revisions (
  book_id         TEXT NOT NULL REFERENCES books(book_id),
  rev             INTEGER NOT NULL,
  content_rev     INTEGER NOT NULL,
  metadata_rev    INTEGER NOT NULL,
  state           TEXT NOT NULL,
  source_sha256   TEXT NOT NULL,
  artifact_sha256 TEXT NOT NULL,
  artifact_size   INTEGER NOT NULL,
  artifact_format TEXT NOT NULL,
  cover_sha256    TEXT,
  cover_image_id  TEXT,
  text_sha256     TEXT NOT NULL,
  text_chars      INTEGER NOT NULL DEFAULT 0,
  minhash         TEXT NOT NULL DEFAULT '',
  idempotency_key TEXT NOT NULL,
  created_at      TEXT NOT NULL,
  record_json     TEXT NOT NULL,
  PRIMARY KEY (book_id, rev)
);
CREATE INDEX IF NOT EXISTS revisions_source ON revisions(source_sha256);
CREATE INDEX IF NOT EXISTS revisions_text ON revisions(text_sha256);
CREATE INDEX IF NOT EXISTS revisions_cover ON revisions(cover_image_id);
CREATE INDEX IF NOT EXISTS revisions_idem ON revisions(idempotency_key);
CREATE INDEX IF NOT EXISTS revisions_content ON revisions(book_id, content_rev);

-- Embedded identifiers of each live book's current revision (identity resolution).
CREATE TABLE IF NOT EXISTS identifiers (
  book_id TEXT NOT NULL,
  scheme  TEXT NOT NULL,
  value   TEXT NOT NULL,
  PRIMARY KEY (scheme, value, book_id)
);
CREATE INDEX IF NOT EXISTS identifiers_book ON identifiers(book_id);

CREATE TABLE IF NOT EXISTS changes (
  change_seq INTEGER PRIMARY KEY AUTOINCREMENT,
  book_id    TEXT NOT NULL,
  rev        INTEGER,
  kind       TEXT NOT NULL CHECK (kind IN ('upsert', 'tombstone')),
  created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS tombstones (
  book_id          TEXT PRIMARY KEY,
  change_seq       INTEGER NOT NULL,
  deleted_at       TEXT NOT NULL,
  reason           TEXT NOT NULL,
  last_rev         INTEGER NOT NULL,
  restorable_until TEXT,
  merged_into      TEXT
);

CREATE TABLE IF NOT EXISTS devices (
  device_id        TEXT PRIMARY KEY,
  token_hash       TEXT NOT NULL UNIQUE,
  hmac_key         BLOB NOT NULL,
  name             TEXT NOT NULL DEFAULT '',
  serial           TEXT NOT NULL DEFAULT '',
  model            TEXT NOT NULL DEFAULT '',
  firmware         TEXT NOT NULL DEFAULT '',
  kobo_device_id   TEXT,
  endpoint_url     TEXT NOT NULL DEFAULT '',
  created_at       TEXT NOT NULL,
  bind_deadline    TEXT,
  bound_at         TEXT,
  last_contact_at  TEXT,
  last_sync_at     TEXT,
  last_ip          TEXT,
  last_user_agent  TEXT,
  last_headers     TEXT,
  baseline_json    TEXT,
  revoked          INTEGER NOT NULL DEFAULT 0
);

-- The ledger: what each device is known to hold. Advanced only by acknowledgments.
CREATE TABLE IF NOT EXISTS device_books (
  device_id              TEXT NOT NULL REFERENCES devices(device_id),
  book_id                TEXT NOT NULL,
  state                  TEXT NOT NULL CHECK (state IN ('acked', 'removed', 'removed_on_kobo')),
  delivered_rev          INTEGER,
  delivered_content_rev  INTEGER,
  delivered_metadata_rev INTEGER,
  excluded               INTEGER NOT NULL DEFAULT 0,
  downloaded_content_rev INTEGER,
  download_state         TEXT NOT NULL DEFAULT 'none',
  download_content_rev   INTEGER,
  download_ranges        TEXT NOT NULL DEFAULT '[]',
  interrupted_count      INTEGER NOT NULL DEFAULT 0,
  first_announced_at     TEXT,
  acked_at               TEXT,
  downloaded_at          TEXT,
  opened_at              TEXT,
  removed_at             TEXT,
  PRIMARY KEY (device_id, book_id)
);

CREATE TABLE IF NOT EXISTS sync_batches (
  batch_id       TEXT PRIMARY KEY,
  device_id      TEXT NOT NULL,
  session_id     TEXT NOT NULL,
  seq            INTEGER NOT NULL,
  envelopes_json TEXT NOT NULL,
  created_at     TEXT NOT NULL,
  acked_at       TEXT,
  discarded      INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS sync_batches_device ON sync_batches(device_id, seq);

CREATE TABLE IF NOT EXISTS reading_states (
  device_id            TEXT NOT NULL,
  book_id              TEXT NOT NULL,
  status               TEXT NOT NULL DEFAULT '',
  progress             REAL,
  location_source      TEXT,
  location_value       TEXT,
  location_type        TEXT,
  device_last_modified TEXT,
  received_seq         INTEGER NOT NULL,
  received_at          TEXT NOT NULL,
  raw_json             TEXT NOT NULL,
  PRIMARY KEY (device_id, book_id)
);

CREATE TABLE IF NOT EXISTS events (
  id        INTEGER PRIMARY KEY AUTOINCREMENT,
  at        TEXT NOT NULL,
  device_id TEXT,
  book_id   TEXT,
  kind      TEXT NOT NULL,
  detail    TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS events_book ON events(book_id, id);

-- Every file that arrived, and what happened to it. Files that need the
-- user's decision stay here (outcome needs_input) with their source in the
-- blob store until resolved.
CREATE TABLE IF NOT EXISTS intake (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  at            TEXT NOT NULL,
  filename      TEXT NOT NULL,
  origin_path   TEXT,
  source_sha256 TEXT,
  created_by    TEXT NOT NULL DEFAULT 'drop',
  outcome       TEXT NOT NULL,
  reason        TEXT NOT NULL DEFAULT '',
  candidate     TEXT,
  options       TEXT NOT NULL DEFAULT '',
  book_id       TEXT,
  rev           INTEGER,
  message       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS intake_outcome ON intake(outcome, id);
CREATE INDEX IF NOT EXISTS intake_origin ON intake(origin_path, id);

CREATE TABLE IF NOT EXISTS watched_files (
  path          TEXT PRIMARY KEY,
  size          INTEGER NOT NULL,
  mtime_ns      INTEGER NOT NULL,
  source_sha256 TEXT,
  book_id       TEXT,
  seen_at       TEXT NOT NULL,
  missing_since TEXT
);
CREATE INDEX IF NOT EXISTS watched_files_book ON watched_files(book_id);

CREATE TABLE IF NOT EXISTS kv (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
