-- +goose Up
CREATE TABLE scores (
    hash        TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    source_yaml TEXT NOT NULL,
    created_at  INTEGER NOT NULL
);

CREATE TABLE performances (
    id              TEXT PRIMARY KEY,
    project         TEXT NOT NULL,
    score_name      TEXT NOT NULL,
    score_hash      TEXT NOT NULL REFERENCES scores(hash),
    state           TEXT NOT NULL,
    priority        INTEGER NOT NULL DEFAULT 0,
    cue_kind        TEXT NOT NULL,
    idempotency_key TEXT UNIQUE,
    created_at      INTEGER NOT NULL,
    started_at      INTEGER,
    ended_at        INTEGER
);
CREATE INDEX performances_state ON performances(state);
CREATE INDEX performances_project ON performances(project, id);

CREATE TABLE parts (
    seq              INTEGER PRIMARY KEY AUTOINCREMENT,
    id               TEXT NOT NULL UNIQUE,
    performance_id   TEXT NOT NULL REFERENCES performances(id),
    section          TEXT NOT NULL,
    attempt          INTEGER NOT NULL,
    infra_failures   INTEGER NOT NULL DEFAULT 0,
    max_attempts     INTEGER NOT NULL,
    state            TEXT NOT NULL,
    instrument       TEXT NOT NULL,
    run              TEXT NOT NULL,
    env_json         TEXT NOT NULL,
    labels_json      TEXT NOT NULL,
    timeout_seconds  INTEGER NOT NULL,
    priority         INTEGER NOT NULL,
    trigger          TEXT NOT NULL DEFAULT '',
    chair_id         TEXT NOT NULL DEFAULT '',
    lease_epoch      INTEGER NOT NULL DEFAULT 0,
    lease_expires_at INTEGER,
    cancel_wanted    INTEGER NOT NULL DEFAULT 0,
    exit_code        INTEGER NOT NULL DEFAULT 0,
    failure_class    TEXT NOT NULL DEFAULT '',
    output_tail      TEXT NOT NULL DEFAULT '',
    created_at       INTEGER NOT NULL,
    started_at       INTEGER,
    ended_at         INTEGER
);
CREATE INDEX parts_queue ON parts(state, priority DESC, seq);
CREATE INDEX parts_performance ON parts(performance_id, seq);
CREATE INDEX parts_lease ON parts(state, lease_expires_at);

CREATE TABLE journal (
    seq         INTEGER PRIMARY KEY AUTOINCREMENT,
    at          INTEGER NOT NULL,
    actor       TEXT NOT NULL,
    entity_kind TEXT NOT NULL,
    entity_id   TEXT NOT NULL,
    event       TEXT NOT NULL,
    data_json   TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX journal_entity ON journal(entity_kind, entity_id, seq);

CREATE TABLE chairs (
    id               TEXT PRIMARY KEY,
    labels_json      TEXT NOT NULL,
    instruments_json TEXT NOT NULL,
    last_seen_at     INTEGER NOT NULL
);

-- +goose Down
DROP TABLE chairs;
DROP TABLE journal;
DROP TABLE parts;
DROP TABLE performances;
DROP TABLE scores;
