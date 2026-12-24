ALTER TABLE snapshots
    ADD COLUMN author text NOT NULL DEFAULT '', -- empty when it is not known
    ADD COLUMN html   text NOT NULL DEFAULT ''; -- the body as GitHub shows it. Empty until Pit reads the item alone

ALTER TABLE jobs DROP CONSTRAINT jobs_kind_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_kind_check CHECK (kind IN ('refresh', 'comment', 'check', 'command', 'draft'));

-- What Pit read out of one text of an issue. A new text or another result gives a new row. The highest revision is the current one.
CREATE TABLE requirements (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    work_item_id bigint NOT NULL REFERENCES work_items,
    revision     integer NOT NULL,
    text_hash    text NOT NULL,   -- of the title and the visible text
    by_ai        boolean NOT NULL,
    reason       text NOT NULL,   -- why there are no clauses, or empty
    again        boolean NOT NULL, -- Pit tries this text again later
    questions    text[] NOT NULL,
    present      text[] NOT NULL, -- which of the fields the AI found
    created_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (work_item_id, revision),
    CHECK (reason <> '' OR NOT again)
);

CREATE TABLE clauses (
    requirement_id bigint NOT NULL REFERENCES requirements,
    position       integer NOT NULL CHECK (position > 0), -- the 2 in #12.2
    text           text NOT NULL CHECK (text <> ''),
    PRIMARY KEY (requirement_id, position)
);
