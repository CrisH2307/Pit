ALTER TABLE jobs DROP CONSTRAINT jobs_kind_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_kind_check
    CHECK (kind IN ('refresh', 'comment', 'check', 'command', 'draft', 'compare', 'propose'));

-- Rules that the AI found in the README and in old issues, because an approver wrote /pit baseline on this issue.
-- They never count. The approver copies the good ones into the issue. The newest row of an issue is the current one.
CREATE TABLE proposals (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    work_item_id bigint NOT NULL REFERENCES work_items,
    input        text NOT NULL DEFAULT '',   -- the texts for the AI, as JSON. Empty until Pit has read them
    read         text[] NOT NULL DEFAULT '{}', -- what is in the input: README, #5
    reason       text NOT NULL DEFAULT '',   -- why there are no rules, or empty
    rules        text[] NOT NULL DEFAULT '{}',
    sources      text[] NOT NULL DEFAULT '{}', -- for each rule, one of the names in "read"
    quotes       text[] NOT NULL DEFAULT '{}', -- for each rule, the words in the source that it comes from
    created_at   timestamptz NOT NULL DEFAULT now(),
    done_at      timestamptz,                -- NULL: Pit still works on it. With a reason, it tries again later
    CHECK (cardinality(rules) = cardinality(sources) AND cardinality(rules) = cardinality(quotes)),
    CHECK (done_at IS NULL OR (reason = '') = (cardinality(rules) > 0))
);

CREATE INDEX proposals_by_item ON proposals (work_item_id, id);
