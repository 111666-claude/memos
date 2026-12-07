-- Memo action item associations: bind a Markdown checkbox's content version and
-- stable structural position to a Space member. Added for the optional action
-- item feature; existing checkboxes and memos are unaffected.
CREATE TABLE IF NOT EXISTS `memo_action_item` (
  `id` INT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  `uid` VARCHAR(255) NOT NULL UNIQUE,
  `memo_id` INT NOT NULL,
  `space_id` INT NOT NULL,
  `creator_id` INT NOT NULL,
  `assignee_id` INT NOT NULL,
  `completed` TINYINT(1) NOT NULL DEFAULT 0,
  `completed_ts` BIGINT NOT NULL DEFAULT 0,
  `completed_by` INT NOT NULL DEFAULT 0,
  `anchor_path` VARCHAR(256) NOT NULL,
  `content_hash` VARCHAR(64) NOT NULL,
  `label` TEXT NOT NULL,
  `same_label_ordinal` INT NOT NULL DEFAULT 0,
  `created_ts` BIGINT NOT NULL DEFAULT (UNIX_TIMESTAMP()),
  `updated_ts` BIGINT NOT NULL DEFAULT (UNIX_TIMESTAMP()),
  CONSTRAINT `fk_memo_action_item_memo` FOREIGN KEY (`memo_id`) REFERENCES `memo` (`id`) ON DELETE CASCADE,
  UNIQUE KEY `uk_memo_action_item_memo_path` (`memo_id`, `anchor_path`),
  KEY `idx_memo_action_item_memo_id` (`memo_id`),
  KEY `idx_memo_action_item_space_id` (`space_id`),
  KEY `idx_memo_action_item_assignee_id` (`assignee_id`)
);
