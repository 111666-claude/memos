-- Persistent idempotency ledger for UserService.CreateUser request_id tokens.
-- (caller_key, request_id) scopes a token to its calling principal;
-- request_fingerprint detects a reused token that carries a different request.
-- The row is inserted in the same transaction as the user it names, so a
-- crash can never leave a ledger row without its user.
CREATE TABLE IF NOT EXISTS `user_create_idempotency` (
  `id` INT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  `caller_key` VARCHAR(256) NOT NULL,
  `request_id` VARCHAR(256) NOT NULL,
  `request_fingerprint` VARCHAR(64) NOT NULL,
  `user_id` INT NOT NULL,
  `created_ts` BIGINT NOT NULL,
  UNIQUE KEY `uk_user_create_idempotency_caller_request` (`caller_key`, `request_id`)
);
