-- +goose Up
ALTER TABLE parts ADD COLUMN sandbox_json TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE parts DROP COLUMN sandbox_json;
