-- +goose Up
CREATE TABLE registration_submission_leases (
    challenge_id TEXT PRIMARY KEY REFERENCES registration_challenges(challenge_id) ON DELETE CASCADE,
    operation_id TEXT NOT NULL UNIQUE,
    payload_hash TEXT NOT NULL,
    claim_token UUID NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL
);

-- +goose Down
DROP TABLE registration_submission_leases;
