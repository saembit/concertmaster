-- +goose Up
-- The class a failed run ended in (thrash, budget, merge_conflict, ...), set when the attempt fails
ALTER TABLE usage_events ADD COLUMN failure_class TEXT NOT NULL DEFAULT '';
CREATE INDEX performances_created ON performances(created_at);

-- +goose Down
DROP INDEX performances_created;
ALTER TABLE usage_events DROP COLUMN failure_class;
