ALTER TABLE jobs DROP CONSTRAINT jobs_kind_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_kind_check CHECK (kind IN ('refresh', 'comment', 'check', 'command', 'draft', 'compare'));

ALTER TABLE analyses ADD COLUMN compare boolean NOT NULL DEFAULT false; -- it compares clauses. Otherwise it drafts them

ALTER TABLE requirements ADD COLUMN not_compared text NOT NULL DEFAULT ''; -- why the last comparison failed, or empty

-- The requirement that Pit shows for each issue: the active one, or else the newest.
CREATE VIEW current_requirements AS
SELECT DISTINCT ON (r.work_item_id) r.*, w.repo_id, w.number,
    -- Its clauses count for other issues.
    r.activated_at IS NOT NULL OR r.approved_at IS NOT NULL AND s.state = 'open' AS counts,
    -- Pit compares it with the clauses that count.
    r.reason = '' AND (r.activated_at IS NOT NULL OR s.state = 'open') AS in_use
FROM requirements r
JOIN work_items w ON w.id = r.work_item_id
CROSS JOIN LATERAL (SELECT state FROM snapshots WHERE work_item_id = w.id ORDER BY seq DESC LIMIT 1) s
ORDER BY r.work_item_id, r.activated_at IS NOT NULL DESC, r.revision DESC;

-- Without the retired ones.
CREATE VIEW current_clauses AS
SELECT r.repo_id, r.work_item_id, r.number, c.position, c.text, c.requirement_id, r.counts
FROM current_requirements r JOIN clauses c ON c.requirement_id = r.id WHERE c.retired_at IS NULL;

-- The clauses of a requirement were compared with this clause of another issue.
CREATE TABLE comparisons (
    requirement_id bigint NOT NULL REFERENCES requirements,
    old_id         bigint NOT NULL,
    old_position   integer NOT NULL,
    complete       boolean NOT NULL, -- false: a part of the AI answer was not usable or had no room for more, so a clash can be missing
    PRIMARY KEY (requirement_id, old_id, old_position),
    FOREIGN KEY (old_id, old_position) REFERENCES clauses
);

-- A possible clash of two clauses. It belongs to their words. It is open while both are there and count, so no row
-- changes if a clause retires or an issue is closed. The issue with the lower ID is always "one".
CREATE TABLE warnings (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, -- the 4 in W4. It always means the same two texts
    one_item   bigint NOT NULL REFERENCES work_items,
    one_text   text NOT NULL,
    one_quote  text NOT NULL,
    two_item   bigint NOT NULL REFERENCES work_items,
    two_text   text NOT NULL,
    two_quote  text NOT NULL,
    why        text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    closed_at  timestamptz, -- an approver accepted a later text without one of the clauses, or a warning about its new words took its place
    CHECK (one_item < two_item)
);

CREATE INDEX warnings_by_two ON warnings (two_item);
CREATE UNIQUE INDEX one_warning_per_pair ON warnings (one_item, two_item, md5(one_text), md5(two_text));
