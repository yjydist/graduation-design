-- +goose Up
CREATE TABLE order_outcome_delivery_leases (
    deployment_id TEXT NOT NULL,
    case_id TEXT NOT NULL,
    send_revision BIGINT NOT NULL,
    check_no BIGINT NOT NULL,
    claim_token UUID NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (deployment_id, case_id, send_revision, check_no),
    FOREIGN KEY (deployment_id, case_id, send_revision, check_no)
        REFERENCES order_outcome_outbox (deployment_id, case_id, send_revision, check_no)
        ON DELETE CASCADE
);

-- +goose Down
DROP TABLE order_outcome_delivery_leases;
