-- +goose Up
-- Messages that must leave the process, written in the same transaction as the event they report
CREATE TABLE outbox (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    target          TEXT NOT NULL,
    event           TEXT NOT NULL,
    payload_json    TEXT NOT NULL,
    dedupe_key      TEXT UNIQUE,
    attempts        INTEGER NOT NULL DEFAULT 0,
    next_attempt_at INTEGER NOT NULL,
    last_error      TEXT NOT NULL DEFAULT '',
    created_at      INTEGER NOT NULL,
    delivered_at    INTEGER,
    dead_at         INTEGER
);
CREATE INDEX outbox_due ON outbox(delivered_at, dead_at, next_attempt_at);
-- ClassifyLatestRun finds a part's newest run
CREATE INDEX usage_events_part ON usage_events(part_id, seq);

-- +goose Down
DROP INDEX usage_events_part;
DROP TABLE outbox;
