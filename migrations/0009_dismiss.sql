-- An approver decided that this warning is not a problem. This is about the exact words, so it stays true while both
-- clauses have them.
ALTER TABLE warnings
    ADD COLUMN dismissed_at     timestamptz,
    ADD COLUMN dismissed_by     text NOT NULL DEFAULT '',
    ADD COLUMN dismissed_reason text NOT NULL DEFAULT '',
    ADD CHECK ((dismissed_at IS NOT NULL) = (dismissed_by <> '')),
    ADD CHECK ((dismissed_at IS NOT NULL) = (dismissed_reason <> ''));
