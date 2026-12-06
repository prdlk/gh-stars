CREATE TABLE meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
) WITHOUT ROWID;
-- keys: schema_version, host, login, created_at, last_list_ok_at,
--       vocab_version, rules_version, cleaner_version, default_engine

CREATE TABLE vocab (
  axis       TEXT NOT NULL CHECK (axis IN ('category','domain')),
  slug       TEXT NOT NULL CHECK (slug GLOB '[a-z0-9]*' AND slug NOT GLOB '*[^a-z0-9-]*'
                                  AND length(slug) BETWEEN 2 AND 24),
  definition TEXT NOT NULL,
  status     TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','proposed','retired')),
  source     TEXT NOT NULL DEFAULT 'seed'   CHECK (source IN ('seed','llm','user')),
  created_at TEXT NOT NULL,
  PRIMARY KEY (axis, slug)
) WITHOUT ROWID;

CREATE TABLE repos (
  id               INTEGER PRIMARY KEY,            -- local id; FTS rowid; id sent to the LLM
  node_id          TEXT    NOT NULL UNIQUE,        -- GitHub node ID; survives renames
  database_id      INTEGER,
  name_with_owner  TEXT    NOT NULL COLLATE NOCASE,
  owner            TEXT    NOT NULL COLLATE NOCASE,
  name             TEXT    NOT NULL COLLATE NOCASE,
  url              TEXT    NOT NULL,
  description      TEXT,
  homepage_url     TEXT,
  starred_at       TEXT    NOT NULL,               -- all times RFC 3339 UTC
  stargazer_count  INTEGER NOT NULL DEFAULT 0,
  fork_count       INTEGER NOT NULL DEFAULT 0,
  primary_language TEXT    COLLATE NOCASE,
  languages_json   TEXT    NOT NULL DEFAULT '[]',  -- [{"name":"Go","bytes":1234}], bytes descending
  topics_text      TEXT    NOT NULL DEFAULT '',    -- topics joined by one space; FTS source
  license_spdx     TEXT    COLLATE NOCASE,         -- NULL when GitHub detects no license
  is_archived      INTEGER NOT NULL DEFAULT 0 CHECK (is_archived IN (0,1)),
  is_fork          INTEGER NOT NULL DEFAULT 0 CHECK (is_fork IN (0,1)),
  is_private       INTEGER NOT NULL DEFAULT 0 CHECK (is_private IN (0,1)),
  default_branch   TEXT,
  created_at       TEXT,
  pushed_at        TEXT,                           -- last push to any branch
  last_commit_at   TEXT,                           -- committedDate at the head of the default branch
  release_tag      TEXT,
  release_at       TEXT,
  primary_category TEXT,                           -- NULL = not classified
  primary_domain   TEXT,
  first_seen_at    TEXT    NOT NULL,
  synced_at        TEXT    NOT NULL,               -- last list pass that returned this row
  sync_gen         INTEGER NOT NULL,               -- sync_runs.id of that pass
  detail_synced_at TEXT,                           -- last hydrate
  detail_pushed_at TEXT,                           -- pushed_at at that hydrate
  unstarred_at     TEXT
);
CREATE INDEX repos_starred_at       ON repos(starred_at DESC, id);
CREATE INDEX repos_name_with_owner  ON repos(name_with_owner);
CREATE INDEX repos_owner            ON repos(owner);
CREATE INDEX repos_primary_language ON repos(primary_language);
CREATE INDEX repos_primary_category ON repos(primary_category);
CREATE INDEX repos_primary_domain   ON repos(primary_domain);
CREATE INDEX repos_sync_gen         ON repos(sync_gen) WHERE unstarred_at IS NULL;

CREATE TABLE repo_topics (
  repo_id INTEGER NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  topic   TEXT    NOT NULL COLLATE NOCASE,
  PRIMARY KEY (topic, repo_id)
) WITHOUT ROWID;
CREATE INDEX repo_topics_repo ON repo_topics(repo_id);

CREATE TABLE repo_languages (
  repo_id  INTEGER NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  language TEXT    NOT NULL COLLATE NOCASE,
  bytes    INTEGER NOT NULL,
  PRIMARY KEY (language, repo_id)
) WITHOUT ROWID;
CREATE INDEX repo_languages_repo ON repo_languages(repo_id);

CREATE TABLE repo_labels (                          -- every category and domain of a repository
  repo_id    INTEGER NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  axis       TEXT    NOT NULL,
  slug       TEXT    NOT NULL,
  is_primary INTEGER NOT NULL DEFAULT 0 CHECK (is_primary IN (0,1)),
  PRIMARY KEY (axis, slug, repo_id),
  FOREIGN KEY (axis, slug) REFERENCES vocab(axis, slug)
) WITHOUT ROWID;
CREATE INDEX repo_labels_repo ON repo_labels(repo_id);

CREATE TABLE classifications (                      -- provenance, one row for each classified repository
  repo_id        INTEGER PRIMARY KEY REFERENCES repos(id) ON DELETE CASCADE,
  method         TEXT    NOT NULL CHECK (method IN ('regex','llm')),
  engine         TEXT,
  model          TEXT,
  prompt_version INTEGER,
  rules_version  INTEGER,
  vocab_version  INTEGER NOT NULL,
  readme_sha     TEXT,
  classified_at  TEXT    NOT NULL
);

CREATE TABLE readmes (                              -- own table: scans of repos never read README pages
  repo_id           INTEGER PRIMARY KEY REFERENCES repos(id) ON DELETE CASCADE,
  status            TEXT    NOT NULL CHECK (status IN ('ok','missing','binary')),
  path              TEXT,
  sha               TEXT,                           -- git blob SHA-1 of the full file: the content hash
  etag              TEXT,                           -- set only by the REST fallback
  text              TEXT    NOT NULL DEFAULT '',    -- raw text, cut to 262,144 bytes at a rune boundary
  excerpt           TEXT    NOT NULL DEFAULT '',    -- cleaned text, 4,000 runes maximum
  byte_size         INTEGER NOT NULL DEFAULT 0,     -- size before the cut
  is_truncated      INTEGER NOT NULL DEFAULT 0 CHECK (is_truncated IN (0,1)),
  fetched_at        TEXT    NOT NULL,
  fetched_pushed_at TEXT                            -- repos.pushed_at at fetch time
);

CREATE TABLE sync_runs (
  id               INTEGER PRIMARY KEY,
  trigger          TEXT    NOT NULL CHECK (trigger IN ('manual','service')),
  status           TEXT    NOT NULL CHECK (status IN ('running','ok','partial','failed')),
  phase            TEXT    NOT NULL CHECK (phase IN ('list','verify','lists','hydrate','classify','done')),
  started_at       TEXT    NOT NULL,
  finished_at      TEXT,
  list_next_page   INTEGER NOT NULL DEFAULT 1,
  seen             INTEGER NOT NULL DEFAULT 0,
  added            INTEGER NOT NULL DEFAULT 0,
  restarred        INTEGER NOT NULL DEFAULT 0,
  unstarred        INTEGER NOT NULL DEFAULT 0,
  hydrated         INTEGER NOT NULL DEFAULT 0,
  hydrate_failed   INTEGER NOT NULL DEFAULT 0,
  readmes_fetched  INTEGER NOT NULL DEFAULT 0,
  readmes_changed  INTEGER NOT NULL DEFAULT 0,
  requests_rest    INTEGER NOT NULL DEFAULT 0,
  requests_graphql INTEGER NOT NULL DEFAULT 0,
  error_code       TEXT,
  error_message    TEXT
);

CREATE VIEW repos_fts_src AS
  SELECT r.id AS id, r.name_with_owner AS name, r.description AS description,
         r.topics_text AS topics, m.text AS readme
  FROM repos r LEFT JOIN readmes m ON m.repo_id = r.id;

CREATE VIRTUAL TABLE repos_fts USING fts5(
  name, description, topics, readme,
  content='repos_fts_src', content_rowid='id',
  tokenize='porter unicode61 remove_diacritics 2'
);

CREATE TRIGGER repos_fts_ai AFTER INSERT ON repos BEGIN
  INSERT INTO repos_fts(rowid, name, description, topics, readme)
  VALUES (new.id, new.name_with_owner, new.description, new.topics_text, NULL);
END;
CREATE TRIGGER repos_fts_au AFTER UPDATE OF name_with_owner, description, topics_text ON repos
WHEN old.name_with_owner IS NOT new.name_with_owner
  OR old.description     IS NOT new.description
  OR old.topics_text     IS NOT new.topics_text
BEGIN
  INSERT INTO repos_fts(repos_fts, rowid, name, description, topics, readme)
  VALUES ('delete', old.id, old.name_with_owner, old.description, old.topics_text,
          (SELECT text FROM readmes WHERE repo_id = old.id));
  INSERT INTO repos_fts(rowid, name, description, topics, readme)
  VALUES (new.id, new.name_with_owner, new.description, new.topics_text,
          (SELECT text FROM readmes WHERE repo_id = new.id));
END;
CREATE TRIGGER repos_fts_ad AFTER DELETE ON repos BEGIN
  INSERT INTO repos_fts(repos_fts, rowid, name, description, topics, readme)
  VALUES ('delete', old.id, old.name_with_owner, old.description, old.topics_text, NULL);
END;
CREATE TRIGGER readmes_fts_ai AFTER INSERT ON readmes BEGIN
  INSERT INTO repos_fts(repos_fts, rowid, name, description, topics, readme)
  SELECT 'delete', r.id, r.name_with_owner, r.description, r.topics_text, NULL
  FROM repos r WHERE r.id = new.repo_id;
  INSERT INTO repos_fts(rowid, name, description, topics, readme)
  SELECT r.id, r.name_with_owner, r.description, r.topics_text, new.text
  FROM repos r WHERE r.id = new.repo_id;
END;
CREATE TRIGGER readmes_fts_au AFTER UPDATE OF text ON readmes
WHEN old.text IS NOT new.text
BEGIN
  INSERT INTO repos_fts(repos_fts, rowid, name, description, topics, readme)
  SELECT 'delete', r.id, r.name_with_owner, r.description, r.topics_text, old.text
  FROM repos r WHERE r.id = new.repo_id;
  INSERT INTO repos_fts(rowid, name, description, topics, readme)
  SELECT r.id, r.name_with_owner, r.description, r.topics_text, new.text
  FROM repos r WHERE r.id = new.repo_id;
END;
CREATE TRIGGER readmes_fts_ad BEFORE DELETE ON readmes BEGIN
  INSERT INTO repos_fts(repos_fts, rowid, name, description, topics, readme)
  SELECT 'delete', r.id, r.name_with_owner, r.description, r.topics_text, old.text
  FROM repos r WHERE r.id = old.repo_id;
  INSERT INTO repos_fts(rowid, name, description, topics, readme)
  SELECT r.id, r.name_with_owner, r.description, r.topics_text, NULL
  FROM repos r WHERE r.id = old.repo_id;
END;

CREATE VIEW repos_v AS                               -- activity is computed at read time
  SELECT r.*,
    CASE
      WHEN r.is_archived = 1 THEN 'archived'
      WHEN r.last_commit_at IS NULL AND r.pushed_at IS NULL THEN 'unknown'
      WHEN julianday('now') - julianday(COALESCE(r.last_commit_at, r.pushed_at)) <= 30  THEN 'active'
      WHEN julianday('now') - julianday(COALESCE(r.last_commit_at, r.pushed_at)) <= 180 THEN 'maintained'
      WHEN julianday('now') - julianday(COALESCE(r.last_commit_at, r.pushed_at)) <= 540 THEN 'slow'
      ELSE 'dormant'
    END AS activity
  FROM repos r;

INSERT INTO meta(key, value) VALUES ('schema_version', '1'), ('vocab_version', '1');
