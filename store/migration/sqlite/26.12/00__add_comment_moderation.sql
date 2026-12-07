-- Author-optional comment review mode.
-- Parent memos opt in with comment_moderation_enabled; COMMENT children carry
-- a compare-and-set review status and version. Existing rows default to
-- instant (NONE) behavior, so old memos keep immediate comments.
ALTER TABLE memo ADD COLUMN comment_moderation_enabled INTEGER NOT NULL DEFAULT 0 CHECK (comment_moderation_enabled IN (0, 1));
ALTER TABLE memo ADD COLUMN comment_review_status TEXT NOT NULL DEFAULT 'NONE' CHECK (comment_review_status IN ('NONE', 'PENDING', 'APPROVED', 'REJECTED'));
ALTER TABLE memo ADD COLUMN comment_review_version INTEGER NOT NULL DEFAULT 0;
