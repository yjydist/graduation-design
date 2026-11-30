-- +goose Up
CREATE TABLE fabric_operation_leases (
    deployment TEXT NOT NULL,
    operation_key TEXT NOT NULL,
    claim_token UUID NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (deployment, operation_key)
);

-- +goose Down
DROP TABLE fabric_operation_leases;
