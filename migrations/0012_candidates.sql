ALTER TABLE jobs DROP CONSTRAINT jobs_kind_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_kind_check
    CHECK (kind IN ('refresh', 'comment', 'check', 'command', 'draft', 'compare', 'propose', 'files', 'test', 'clean'));

ALTER TABLE queue_entries DROP CONSTRAINT queue_entries_result_check;
ALTER TABLE queue_entries ADD CONSTRAINT queue_entries_result_check
    CHECK (result IN ('', 'changed', 'held', 'conflict', 'fail', 'flaky', 'error'));

-- A merge of a pull request with the target branch, which the workflows test. The names of the branches are saved before
-- they exist, so Pit can always clean up.
CREATE TABLE candidates (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    repo_id     bigint NOT NULL REFERENCES repos,
    entry_id    bigint NOT NULL REFERENCES queue_entries,
    base_sha    text NOT NULL,            -- the target branch
    head_sha    text NOT NULL,            -- the pull request
    workflows   text[] NOT NULL,          -- the files that must pass, as the policy file said at the start
    temporary   text NOT NULL UNIQUE,     -- the branch on which GitHub merges
    branch      text NOT NULL UNIQUE,     -- the branch on which the workflows run
    merge_sha   text NOT NULL DEFAULT '', -- empty: not made yet
    created_at  timestamptz NOT NULL DEFAULT now(),
    started_at  timestamptz,              -- when the test branch was there
    passed_at   timestamptz,              -- all workflows passed. It stays open for the landing
    ended_at    timestamptz,
    result      text NOT NULL DEFAULT '' CHECK (result IN ('', 'dropped', 'conflict', 'fail', 'flaky', 'error')),
    reason      text NOT NULL DEFAULT '', -- Pit's own words for the comment
    url         text NOT NULL DEFAULT '', -- the run that decided
    cleaned     boolean NOT NULL DEFAULT false, -- the branches are gone
    CHECK ((ended_at IS NULL) = (result = '')),
    CHECK (result <> 'dropped' OR reason <> '')
);

CREATE UNIQUE INDEX one_open_candidate ON candidates (repo_id) WHERE ended_at IS NULL;
CREATE INDEX candidates_by_entry ON candidates (entry_id, id);
