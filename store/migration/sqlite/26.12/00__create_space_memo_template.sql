-- Versioned per-space memo templates: one template per space, one row per version.
CREATE TABLE IF NOT EXISTS space_memo_template (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  space_id INTEGER NOT NULL,
  uid TEXT NOT NULL,
  version BIGINT NOT NULL CHECK (version > 0),
  payload TEXT NOT NULL DEFAULT '{}',
  created_ts BIGINT NOT NULL DEFAULT (strftime('%s', 'now')),
  updated_ts BIGINT NOT NULL DEFAULT (strftime('%s', 'now')),
  UNIQUE(space_id, version)
);

CREATE INDEX IF NOT EXISTS idx_space_memo_template_space_id ON space_memo_template(space_id, version DESC);
