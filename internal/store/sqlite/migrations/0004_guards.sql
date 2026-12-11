-- +goose Up
ALTER TABLE parts ADD COLUMN chain_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE parts ADD COLUMN failure_sig TEXT NOT NULL DEFAULT '';
ALTER TABLE parts ADD COLUMN sig_repeats INTEGER NOT NULL DEFAULT 0;
CREATE TABLE quota (
    chair_id TEXT NOT NULL,
    instrument TEXT NOT NULL,
    exhausted_until INTEGER NOT NULL,
    PRIMARY KEY (chair_id, instrument)
);

-- +goose Down
DROP TABLE quota;
ALTER TABLE parts DROP COLUMN sig_repeats;
ALTER TABLE parts DROP COLUMN failure_sig;
ALTER TABLE parts DROP COLUMN chain_json;
