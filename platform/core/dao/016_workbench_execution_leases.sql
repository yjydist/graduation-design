-- +goose Up
ALTER TABLE workbench_runs
    ADD COLUMN lease_token UUID,
    ADD COLUMN lease_until TIMESTAMPTZ;
ALTER TABLE workbench_dispatch
    ADD COLUMN lease_token UUID,
    ADD COLUMN lease_until TIMESTAMPTZ;

-- +goose Down
ALTER TABLE workbench_dispatch DROP COLUMN lease_until, DROP COLUMN lease_token;
ALTER TABLE workbench_runs DROP COLUMN lease_until, DROP COLUMN lease_token;
