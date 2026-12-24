-- One row per call to the AI. It is the record, the cache and the budget in one. Costs are in millionths of a
-- US dollar.
CREATE TABLE analyses (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    work_item_id   bigint NOT NULL REFERENCES work_items,
    settings       text NOT NULL, -- a hash of the address, the model, its allowed names and the longest answer in the policy file
    model          text NOT NULL, -- the name that Pit asked for
    prompt_version text NOT NULL,
    input_hash     text NOT NULL,
    by_approver    boolean NOT NULL, -- an approver wrote the text
    -- running: also after a crash. refused: the server did no work, so the call does not count.
    state          text NOT NULL DEFAULT 'running' CHECK (state IN ('running', 'done', 'not_run', 'refused')),
    reserved       bigint NOT NULL CHECK (reserved >= 0), -- the highest possible cost
    cost           bigint CHECK (cost >= 0),              -- NULL: not known, so the reserved cost counts
    answered_by    text NOT NULL DEFAULT '',              -- the model that really answered
    output         text NOT NULL DEFAULT '',
    reason         text NOT NULL DEFAULT '',              -- why there is no output
    created_at     timestamptz NOT NULL DEFAULT now(),
    CHECK ((state = 'done') = (output <> '')),
    CHECK ((state IN ('not_run', 'refused')) = (reason <> ''))
);

CREATE INDEX analyses_by_input ON analyses (input_hash);
CREATE INDEX analyses_by_time ON analyses (created_at);
