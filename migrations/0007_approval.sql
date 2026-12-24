-- The rows before this version were never approved. Pit drafts them again.
DELETE FROM clauses;
DELETE FROM requirements;
UPDATE jobs SET state = 'pending', wanted_rev = wanted_rev + 1, lease_until = NULL, attempts = 0, run_after = now()
WHERE kind = 'draft';

ALTER TABLE requirements
    ADD COLUMN code         text UNIQUE, -- what an approver writes. Random, so nobody can prepare a text for it
    ADD COLUMN approved_by  text,
    ADD COLUMN approved_at  timestamptz,
    ADD COLUMN activated_at timestamptz, -- from now on the clauses count, except those that are retired
    ADD CHECK ((code IS NULL) = (reason <> '')),
    ADD CHECK ((approved_by IS NULL) = (approved_at IS NULL)),
    ADD CHECK (activated_at IS NULL OR approved_at IS NOT NULL),
    ADD CHECK (approved_at IS NULL OR code IS NOT NULL);

-- An issue becomes active once. After that, #12.2 always means the same words.
CREATE UNIQUE INDEX one_active_requirement ON requirements (work_item_id) WHERE activated_at IS NOT NULL;

ALTER TABLE clauses
    ADD COLUMN retired_at     timestamptz,
    ADD COLUMN retired_reason text,
    ADD CHECK ((retired_at IS NULL) = (retired_reason IS NULL));

-- "Supersedes: #3.1" in an issue. The old clause retires when the new requirement becomes active.
CREATE TABLE replacements (
    requirement_id bigint NOT NULL REFERENCES requirements,
    old_id         bigint NOT NULL,
    old_position   integer NOT NULL,
    PRIMARY KEY (requirement_id, old_id, old_position),
    FOREIGN KEY (old_id, old_position) REFERENCES clauses
);

-- "Requirement: #12" in a pull request. After the merge, the rows stay as they are.
CREATE TABLE links (
    work_item_id bigint NOT NULL REFERENCES work_items, -- the pull request
    issue        integer NOT NULL,                      -- a number that a person wrote, so it can be wrong
    landed_at    timestamptz,                           -- when it was merged into the target branch
    PRIMARY KEY (work_item_id, issue)
);

CREATE INDEX links_by_issue ON links (issue);
