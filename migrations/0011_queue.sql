ALTER TABLE jobs DROP CONSTRAINT jobs_kind_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_kind_check CHECK (kind IN ('refresh', 'comment', 'check', 'command', 'draft', 'compare', 'propose', 'files'));

ALTER TABLE snapshots ADD COLUMN draft boolean NOT NULL DEFAULT false; -- a pull request that is not ready

-- What Pit read about the files of a pull request. Only with the merge queue.
CREATE TABLE pulls (
    work_item_id bigint PRIMARY KEY REFERENCES work_items,
    head_sha     text NOT NULL,
    base_branch  text NOT NULL,
    fork         boolean NOT NULL, -- the commits are in another repository
    files        text[] NOT NULL,  -- also the old names of moved files
    complete     boolean NOT NULL  -- false: GitHub did not list all files
);

-- A code that an approver writes to queue a pull request. It stands for exactly the facts that the comment showed.
CREATE TABLE queue_codes (
    code         text PRIMARY KEY, -- random, so nobody can prepare a commit for it
    id           bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
    work_item_id bigint NOT NULL REFERENCES work_items,
    facts        text NOT NULL,    -- JSON: the commit, the branch, the requirements and what the approver accepts
    created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX queue_codes_by_item ON queue_codes (work_item_id, id);

-- One row for each time that an approver queued a pull request.
CREATE TABLE queue_entries (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    work_item_id bigint NOT NULL REFERENCES work_items,
    code         text NOT NULL REFERENCES queue_codes,
    actor        text NOT NULL,
    reason       text NOT NULL,    -- why the approver accepts what is missing, or empty
    created_at   timestamptz NOT NULL DEFAULT now(),
    ended_at     timestamptz,      -- NULL: it is in the queue
    result       text NOT NULL DEFAULT '' CHECK (result IN ('', 'changed', 'held')),
    ended_by     text NOT NULL DEFAULT '', -- the approver who took it out, or empty
    ended_reason text NOT NULL DEFAULT '', -- what this approver wrote
    CHECK ((ended_at IS NULL) = (result = ''))
);

CREATE UNIQUE INDEX one_open_entry ON queue_entries (work_item_id) WHERE ended_at IS NULL;
