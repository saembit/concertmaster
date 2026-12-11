-- +goose Up
ALTER TABLE performances ADD COLUMN output_state TEXT NOT NULL DEFAULT '';
ALTER TABLE performances ADD COLUMN output_url TEXT NOT NULL DEFAULT '';
ALTER TABLE performances ADD COLUMN output_error TEXT NOT NULL DEFAULT '';
ALTER TABLE performances ADD COLUMN output_attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE performances ADD COLUMN output_next_at INTEGER NOT NULL DEFAULT 0;
CREATE INDEX performances_output ON performances(output_state, output_next_at);

-- +goose Down
DROP INDEX performances_output;
ALTER TABLE performances DROP COLUMN output_next_at;
ALTER TABLE performances DROP COLUMN output_attempts;
ALTER TABLE performances DROP COLUMN output_error;
ALTER TABLE performances DROP COLUMN output_url;
ALTER TABLE performances DROP COLUMN output_state;
