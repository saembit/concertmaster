-- +goose Up
ALTER TABLE performances ADD COLUMN workspace_repo TEXT NOT NULL DEFAULT '';
ALTER TABLE performances ADD COLUMN workspace_ref TEXT NOT NULL DEFAULT '';
ALTER TABLE performances ADD COLUMN base_sha TEXT NOT NULL DEFAULT '';
ALTER TABLE parts ADD COLUMN checkpoint TEXT NOT NULL DEFAULT '';
ALTER TABLE parts ADD COLUMN base_sha TEXT NOT NULL DEFAULT '';
CREATE INDEX parts_chair ON parts(chair_id, state);

-- +goose Down
DROP INDEX parts_chair;
ALTER TABLE parts DROP COLUMN base_sha;
ALTER TABLE parts DROP COLUMN checkpoint;
ALTER TABLE performances DROP COLUMN base_sha;
ALTER TABLE performances DROP COLUMN workspace_ref;
ALTER TABLE performances DROP COLUMN workspace_repo;
