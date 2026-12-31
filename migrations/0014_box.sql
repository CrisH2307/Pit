ALTER TABLE jobs DROP CONSTRAINT jobs_kind_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_kind_check
    CHECK (kind IN ('refresh', 'comment', 'check', 'command', 'draft', 'compare', 'propose', 'files', 'test', 'clean', 'box'));
