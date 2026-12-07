-- Versioned per-space memo templates: one template per space, one row per version.
CREATE TABLE IF NOT EXISTS space_memo_template (
  id SERIAL PRIMARY KEY,
  space_id INTEGER NOT NULL,
  uid TEXT NOT NULL,
  version BIGINT NOT NULL CHECK (version > 0),
  payload JSONB NOT NULL DEFAULT '{}',
  created_ts BIGINT NOT NULL DEFAULT EXTRACT(EPOCH FROM NOW()),
  updated_ts BIGINT NOT NULL DEFAULT EXTRACT(EPOCH FROM NOW()),
  UNIQUE(space_id, version)
);

CREATE INDEX IF NOT EXISTS idx_space_memo_template_space_id ON space_memo_template(space_id, version DESC);
