-- Persistent idempotency ledger for UserService.CreateUser request_id tokens.
-- (caller_key, request_id) scopes a token to its calling principal;
-- request_fingerprint detects a reused token that carries a different request.
-- The row is inserted in the same transaction as the user it names, so a
-- crash can never leave a ledger row without its user.
CREATE TABLE IF NOT EXISTS user_create_idempotency (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  caller_key TEXT NOT NULL,
  request_id TEXT NOT NULL,
  request_fingerprint TEXT NOT NULL,
  user_id INTEGER NOT NULL,
  created_ts BIGINT NOT NULL,
  UNIQUE (caller_key, request_id)
);
