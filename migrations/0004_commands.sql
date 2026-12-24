ALTER TABLE repos
    ADD COLUMN first_polled_at timestamptz, -- GitHub's time of the first scan. Older commands are ignored
    ADD COLUMN target_branch   text NOT NULL DEFAULT '';
UPDATE repos SET first_polled_at = polled_at;

ALTER TABLE snapshots
    ADD COLUMN base_branch text NOT NULL DEFAULT ''; -- empty for issues, and when it is not known

ALTER TABLE jobs DROP CONSTRAINT jobs_kind_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_kind_check CHECK (kind IN ('refresh', 'comment', 'check', 'command'));

-- Each /pit comment. The primary key makes sure that one comment never acts twice.
CREATE TABLE commands (
    comment_id   bigint PRIMARY KEY,
    work_item_id bigint NOT NULL REFERENCES work_items,
    actor        text NOT NULL,
    body         text NOT NULL,    -- as Pit first read it
    created_at   timestamptz NOT NULL,
    edited       boolean NOT NULL, -- it was already edited at that time, so it must not run
    outcome      text CHECK (outcome IN ('answered', 'ignored')), -- NULL: it waits. ignored: not an approver
    answer       text NOT NULL DEFAULT '',
    ran_at       timestamptz,
    CHECK ((outcome IS NULL) = (ran_at IS NULL))
);

CREATE INDEX commands_by_item ON commands (work_item_id, comment_id);
