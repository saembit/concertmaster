-- +goose Up
-- A sector is one person's unit on a shared fleet; its name is the project its performances use
CREATE TABLE sectors (
    name        TEXT PRIMARY KEY,
    owner       TEXT NOT NULL,
    config_yaml TEXT NOT NULL,
    config_hash TEXT NOT NULL,
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
);
-- Members are rewritten from the config on every apply; logins are stored lowercase
CREATE TABLE sector_members (
    sector TEXT NOT NULL REFERENCES sectors(name) ON DELETE CASCADE,
    login  TEXT NOT NULL,
    role   TEXT NOT NULL,
    PRIMARY KEY (sector, login)
);
CREATE INDEX sector_members_login ON sector_members(login);
CREATE INDEX sectors_owner ON sectors(lower(owner));
-- A session is a loaded sector with a deadline, walking the ramp down ladder as it nears
CREATE TABLE sector_sessions (
    id              TEXT PRIMARY KEY,
    sector          TEXT NOT NULL REFERENCES sectors(name),
    chair_id        TEXT NOT NULL DEFAULT '',
    state           TEXT NOT NULL,
    stage           TEXT NOT NULL,
    agent_state     TEXT NOT NULL,
    started_at      INTEGER NOT NULL,
    deadline_at     INTEGER NOT NULL,
    deadline_reason TEXT NOT NULL,
    ended_at        INTEGER,
    end_reason      TEXT NOT NULL DEFAULT '',
    -- The sector config the session opened with; reapplying the sector only affects later sessions
    config_yaml     TEXT NOT NULL
);
CREATE INDEX sector_sessions_sector ON sector_sessions(sector, started_at);
CREATE INDEX sector_sessions_state ON sector_sessions(state);
-- Only one session per sector may be open at a time
CREATE UNIQUE INDEX sector_sessions_one_open ON sector_sessions(sector) WHERE state != 'ended';
-- Notes agents leave when they wind down, shown and fed back at the next session
CREATE TABLE handoffs (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    sector     TEXT NOT NULL REFERENCES sectors(name),
    session_id TEXT NOT NULL REFERENCES sector_sessions(id),
    agent      TEXT NOT NULL,
    body       TEXT NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX handoffs_session ON handoffs(session_id, id);

-- +goose Down
DROP TABLE handoffs;
DROP INDEX sector_sessions_one_open;
DROP INDEX sector_sessions_state;
DROP INDEX sector_sessions_sector;
DROP TABLE sector_sessions;
DROP INDEX sectors_owner;
DROP INDEX sector_members_login;
DROP TABLE sector_members;
DROP TABLE sectors;
