-- Memo action item associations: bind a Markdown checkbox's content version and
-- stable structural position to a Space member. Added for the optional action
-- item feature; existing checkboxes and memos are unaffected.
CREATE TABLE IF NOT EXISTS memo_action_item (
  id SERIAL PRIMARY KEY,
  uid TEXT NOT NULL UNIQUE,
  memo_id INTEGER NOT NULL,
  space_id INTEGER NOT NULL,
  creator_id INTEGER NOT NULL,
  assignee_id INTEGER NOT NULL,
  completed BOOLEAN NOT NULL DEFAULT FALSE,
  completed_ts BIGINT NOT NULL DEFAULT 0,
  completed_by INTEGER NOT NULL DEFAULT 0,
  anchor_path TEXT NOT NULL,
  content_hash TEXT NOT NULL,
  label TEXT NOT NULL DEFAULT '',
  same_label_ordinal INTEGER NOT NULL DEFAULT 0,
  created_ts BIGINT NOT NULL DEFAULT EXTRACT(EPOCH FROM NOW()),
  updated_ts BIGINT NOT NULL DEFAULT EXTRACT(EPOCH FROM NOW()),
  FOREIGN KEY (memo_id) REFERENCES memo(id) ON DELETE CASCADE,
  UNIQUE(memo_id, anchor_path)
);

CREATE INDEX IF NOT EXISTS idx_memo_action_item_memo_id ON memo_action_item(memo_id);
CREATE INDEX IF NOT EXISTS idx_memo_action_item_space_id ON memo_action_item(space_id);
CREATE INDEX IF NOT EXISTS idx_memo_action_item_assignee_id ON memo_action_item(assignee_id);
