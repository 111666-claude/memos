-- Author-optional comment review mode.
-- Parent memos opt in with comment_moderation_enabled; COMMENT children carry
-- a compare-and-set review status and version. Existing rows default to
-- instant (NONE) behavior, so old memos keep immediate comments.
ALTER TABLE `memo`
  ADD COLUMN `comment_moderation_enabled` BOOLEAN NOT NULL DEFAULT FALSE,
  ADD COLUMN `comment_review_status` VARCHAR(32) NOT NULL DEFAULT 'NONE',
  ADD COLUMN `comment_review_version` INT NOT NULL DEFAULT 0;
