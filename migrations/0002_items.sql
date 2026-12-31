ALTER TABLE repos
    ADD COLUMN polled_at timestamptz; -- GitHub's time of the last saved poll. NULL: the first scan is not finished

-- What an item looked like. Rows are never changed. The highest seq is the current one.
CREATE TABLE snapshots (
    work_item_id bigint NOT NULL REFERENCES work_items,
    seq          integer NOT NULL,
    is_pr        boolean NOT NULL,
    state        text NOT NULL CHECK (state IN ('open', 'closed', 'merged', 'gone')),
    title        text NOT NULL,
    body         text NOT NULL,
    head_sha     text NOT NULL, -- empty for issues, and for old pull requests that were closed before the first scan
    seen_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (work_item_id, seq)
);

-- Webhook deliveries. The payload is only a hint, so only its number is kept.
CREATE TABLE deliveries (
    id          text PRIMARY KEY, -- X-GitHub-Delivery
    event       text NOT NULL,
    item_number integer,
    received_at timestamptz NOT NULL DEFAULT now()
);
