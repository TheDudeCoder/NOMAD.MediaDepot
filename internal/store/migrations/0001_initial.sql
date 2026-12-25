CREATE TABLE jobs (
    seq            INTEGER PRIMARY KEY AUTOINCREMENT,
    id             TEXT    NOT NULL UNIQUE,
    provider_id    TEXT    NOT NULL,
    item_id        TEXT    NOT NULL,
    file_id        TEXT    NOT NULL,
    canonical      TEXT    NOT NULL UNIQUE,
    title          TEXT    NOT NULL,
    file_title     TEXT    NOT NULL,
    kind           TEXT    NOT NULL,
    source_url     TEXT    NOT NULL,
    rights_label   TEXT    NOT NULL,
    license_url    TEXT    NOT NULL,
    rel_path       TEXT    NOT NULL UNIQUE COLLATE NOCASE,
    state          TEXT    NOT NULL,
    message        TEXT    NOT NULL DEFAULT '',
    expected_bytes INTEGER NOT NULL DEFAULT 0,
    received_bytes INTEGER NOT NULL DEFAULT 0,
    sha1           TEXT    NOT NULL DEFAULT '',
    etag           TEXT    NOT NULL DEFAULT '',
    last_modified  TEXT    NOT NULL DEFAULT '',
    created_at     INTEGER NOT NULL,
    completed_at   INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX jobs_by_state ON jobs (state, seq);

CREATE TABLE admin (
    id            INTEGER PRIMARY KEY CHECK (id = 1),
    username      TEXT NOT NULL,
    password_hash TEXT NOT NULL
) STRICT;

CREATE TABLE sessions (
    token_hash BLOB    PRIMARY KEY,
    expires_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

CREATE TABLE settings (
    id   INTEGER PRIMARY KEY CHECK (id = 1),
    json TEXT NOT NULL
) STRICT;
