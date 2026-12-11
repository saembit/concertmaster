-- +goose Up
CREATE TABLE registrations (
    project        TEXT NOT NULL,
    name           TEXT NOT NULL,
    score_hash     TEXT NOT NULL REFERENCES scores(hash),
    webhook_secret TEXT NOT NULL,
    created_at     INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL,
    PRIMARY KEY (project, name)
);
CREATE TABLE cue_state (
    cue_ref        TEXT PRIMARY KEY,
    last_fired_at  INTEGER NOT NULL
);
ALTER TABLE performances ADD COLUMN cue_ref TEXT NOT NULL DEFAULT '';
CREATE INDEX performances_cue ON performances(cue_ref, state);

-- +goose Down
DROP INDEX performances_cue;
ALTER TABLE performances DROP COLUMN cue_ref;
DROP TABLE cue_state;
DROP TABLE registrations;
