-- +goose Up
ALTER TABLE performances ADD COLUMN params_json TEXT NOT NULL DEFAULT '{}';

ALTER TABLE parts ADD COLUMN prompt TEXT NOT NULL DEFAULT '';
ALTER TABLE parts ADD COLUMN model TEXT NOT NULL DEFAULT '';
ALTER TABLE parts ADD COLUMN permissions TEXT NOT NULL DEFAULT '';
ALTER TABLE parts ADD COLUMN feedback TEXT NOT NULL DEFAULT '';
ALTER TABLE parts ADD COLUMN not_before INTEGER;
ALTER TABLE parts ADD COLUMN rate_limits INTEGER NOT NULL DEFAULT 0;
ALTER TABLE parts ADD COLUMN has_diff INTEGER NOT NULL DEFAULT 0;
ALTER TABLE parts ADD COLUMN usage_model TEXT NOT NULL DEFAULT '';
ALTER TABLE parts ADD COLUMN tokens_in INTEGER NOT NULL DEFAULT 0;
ALTER TABLE parts ADD COLUMN tokens_out INTEGER NOT NULL DEFAULT 0;
ALTER TABLE parts ADD COLUMN tokens_cache_read INTEGER NOT NULL DEFAULT 0;
ALTER TABLE parts ADD COLUMN tokens_cache_write INTEGER NOT NULL DEFAULT 0;
ALTER TABLE parts ADD COLUMN cost_micros INTEGER NOT NULL DEFAULT 0;

-- One row per instrument run that reported usage; the raw material for analytics
CREATE TABLE usage_events (
    seq                INTEGER PRIMARY KEY AUTOINCREMENT,
    at                 INTEGER NOT NULL,
    performance_id     TEXT NOT NULL REFERENCES performances(id),
    part_id            TEXT NOT NULL REFERENCES parts(id),
    section            TEXT NOT NULL,
    attempt            INTEGER NOT NULL,
    instrument         TEXT NOT NULL,
    model              TEXT NOT NULL,
    chair_id           TEXT NOT NULL,
    exit_reason        TEXT NOT NULL,
    duration_ms        INTEGER NOT NULL,
    tokens_in          INTEGER NOT NULL,
    tokens_out         INTEGER NOT NULL,
    tokens_cache_read  INTEGER NOT NULL,
    tokens_cache_write INTEGER NOT NULL,
    cost_micros        INTEGER NOT NULL
);
CREATE INDEX usage_events_at ON usage_events(at);
CREATE INDEX usage_events_performance ON usage_events(performance_id, seq);

-- The diff motif each attempt left in its workdir
CREATE TABLE diffs (
    part_id      TEXT NOT NULL REFERENCES parts(id),
    attempt      INTEGER NOT NULL,
    content      TEXT NOT NULL,
    size_bytes   INTEGER NOT NULL,
    is_truncated INTEGER NOT NULL,
    created_at   INTEGER NOT NULL,
    PRIMARY KEY (part_id, attempt)
);

-- +goose Down
DROP TABLE diffs;
DROP TABLE usage_events;
ALTER TABLE parts DROP COLUMN cost_micros;
ALTER TABLE parts DROP COLUMN tokens_cache_write;
ALTER TABLE parts DROP COLUMN tokens_cache_read;
ALTER TABLE parts DROP COLUMN tokens_out;
ALTER TABLE parts DROP COLUMN tokens_in;
ALTER TABLE parts DROP COLUMN usage_model;
ALTER TABLE parts DROP COLUMN has_diff;
ALTER TABLE parts DROP COLUMN rate_limits;
ALTER TABLE parts DROP COLUMN not_before;
ALTER TABLE parts DROP COLUMN feedback;
ALTER TABLE parts DROP COLUMN permissions;
ALTER TABLE parts DROP COLUMN model;
ALTER TABLE parts DROP COLUMN prompt;
ALTER TABLE performances DROP COLUMN params_json;
