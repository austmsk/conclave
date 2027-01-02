-- What the model ran with, why it declined, and its prompt-cache use
-- (Milestone 2, ticket 1).
--
-- effort and task_budget are provenance, so they are columns for the same
-- reason the model and prompt version are (00001): Milestone 2 groups
-- results by them. NULL means the setting was not sent, which is also true
-- of every attempt from before this migration.
--
-- The cache columns are parts of input_tokens, which already includes them.
-- Existing rows read 0, which is true: caching was never requested before
-- this migration.

-- +goose Up

ALTER TABLE attempts
    ADD COLUMN effort             text   CHECK (effort <> ''),
    ADD COLUMN task_budget        bigint CHECK (task_budget > 0),
    ADD COLUMN refusal_category   text   CHECK (refusal_category <> ''),
    ADD COLUMN cache_write_tokens bigint NOT NULL DEFAULT 0 CHECK (cache_write_tokens >= 0),
    ADD COLUMN cache_read_tokens  bigint NOT NULL DEFAULT 0 CHECK (cache_read_tokens >= 0),
    -- IS NOT DISTINCT FROM, because a plain = is NULL when reason is NULL,
    -- and a CHECK accepts NULL.
    ADD CONSTRAINT attempts_refusal_category_needs_refused
        CHECK (refusal_category IS NULL OR reason IS NOT DISTINCT FROM 'refused');

ALTER TABLE cost_events
    ADD COLUMN cache_write_tokens bigint NOT NULL DEFAULT 0 CHECK (cache_write_tokens >= 0),
    ADD COLUMN cache_read_tokens  bigint NOT NULL DEFAULT 0 CHECK (cache_read_tokens >= 0);

-- +goose Down

ALTER TABLE cost_events
    DROP COLUMN cache_read_tokens,
    DROP COLUMN cache_write_tokens;

ALTER TABLE attempts
    DROP CONSTRAINT attempts_refusal_category_needs_refused,
    DROP COLUMN cache_read_tokens,
    DROP COLUMN cache_write_tokens,
    DROP COLUMN refusal_category,
    DROP COLUMN task_budget,
    DROP COLUMN effort;
