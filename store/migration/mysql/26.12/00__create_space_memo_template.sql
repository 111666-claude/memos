-- Versioned per-space memo templates: one template per space, one row per version.
CREATE TABLE IF NOT EXISTS `space_memo_template` (
  `id` INT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  `space_id` INT NOT NULL,
  `uid` VARCHAR(256) NOT NULL,
  `version` BIGINT NOT NULL,
  `payload` JSON NOT NULL,
  `created_ts` BIGINT NOT NULL DEFAULT (UNIX_TIMESTAMP()),
  `updated_ts` BIGINT NOT NULL DEFAULT (UNIX_TIMESTAMP()),
  UNIQUE (`space_id`, `version`)
);

CREATE INDEX `idx_space_memo_template_space_id` ON `space_memo_template`(`space_id`, `version`);
