CREATE TABLE repos (
    id        bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    full_name text NOT NULL UNIQUE
);

-- One row per issue or pull request.
CREATE TABLE work_items (
    id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    repo_id bigint NOT NULL REFERENCES repos,
    number  integer NOT NULL,
    UNIQUE (repo_id, number)
);

-- One row per item and kind of work. It is reused, so many requests never create many jobs.
CREATE TABLE jobs (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    work_item_id bigint NOT NULL REFERENCES work_items,
    kind         text NOT NULL CHECK (kind IN ('refresh', 'comment')),
    state        text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'running', 'done', 'failed')),
    wanted_rev   bigint NOT NULL DEFAULT 1, -- grows with each request
    claimed_rev  bigint NOT NULL DEFAULT 0, -- the revision the current worker started with
    done_rev     bigint NOT NULL DEFAULT 0, -- the revision that was last finished
    token        bigint NOT NULL DEFAULT 0, -- fencing token, grows with each claim
    lease_until  timestamptz,
    attempts     integer NOT NULL DEFAULT 0,
    last_error   text NOT NULL DEFAULT '',
    requested_at timestamptz NOT NULL DEFAULT now(),
    run_after    timestamptz NOT NULL DEFAULT now(),
    UNIQUE (work_item_id, kind),
    CHECK (done_rev <= claimed_rev AND claimed_rev <= wanted_rev),
    CHECK ((state = 'running') = (lease_until IS NOT NULL)),
    CHECK (state <> 'done' OR done_rev = wanted_rev)
);

CREATE INDEX jobs_open ON jobs (requested_at, id) WHERE state IN ('pending', 'running');
