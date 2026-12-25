ALTER TABLE queue_entries DROP CONSTRAINT queue_entries_result_check;
ALTER TABLE queue_entries ADD CONSTRAINT queue_entries_result_check
    CHECK (result IN ('', 'changed', 'held', 'conflict', 'fail', 'flaky', 'error', 'landed'));
-- An approver said that this pull request repairs the target branch.
ALTER TABLE queue_entries ADD COLUMN repair boolean NOT NULL DEFAULT false;

ALTER TABLE candidates DROP CONSTRAINT candidates_result_check;
ALTER TABLE candidates ADD CONSTRAINT candidates_result_check
    CHECK (result IN ('', 'dropped', 'conflict', 'fail', 'flaky', 'error', 'landed'));
ALTER TABLE candidates ADD COLUMN target text NOT NULL DEFAULT '';        -- the target branch
UPDATE candidates c SET target = r.target_branch FROM repos r WHERE r.id = c.repo_id;
-- Pit decided to move the target branch to the merge commit. From here on, only the target branch can stop it.
ALTER TABLE candidates ADD COLUMN landing_at timestamptz;
ALTER TABLE candidates ADD COLUMN tries int NOT NULL DEFAULT 0;           -- how often GitHub got the request and answered
ALTER TABLE candidates ADD CHECK (landing_at IS NULL OR passed_at IS NOT NULL);
ALTER TABLE candidates ADD CHECK (result <> 'landed' OR landing_at IS NOT NULL);

-- Times in which Pit merges nothing.
CREATE TABLE pauses (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    repo_id    bigint NOT NULL REFERENCES repos,
    reason     text NOT NULL CHECK (reason IN ('broken', 'refused', 'moved back')),
    sha        text NOT NULL,            -- the commit of the target branch that Pit saw, or empty
    url        text NOT NULL,            -- the failed run, or empty
    created_at timestamptz NOT NULL DEFAULT now(),
    ended_at   timestamptz,
    ended_by   text NOT NULL DEFAULT ''  -- the approver. Empty: a pull request repaired the target branch
);
CREATE UNIQUE INDEX one_open_pause ON pauses (repo_id) WHERE ended_at IS NULL;
