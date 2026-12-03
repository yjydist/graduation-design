CREATE TABLE IF NOT EXISTS fabric_head (
    deployment TEXT PRIMARY KEY,
    block_no BIGINT NOT NULL,
    hash TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS fabric_block (
    deployment TEXT NOT NULL,
    block_no BIGINT NOT NULL,
    hash TEXT NOT NULL,
    parent TEXT NOT NULL,
    data BYTEA NOT NULL,
    PRIMARY KEY (deployment, block_no)
);

CREATE TABLE IF NOT EXISTS fabric_version (
    deployment TEXT NOT NULL,
    key TEXT NOT NULL,
    block_no BIGINT NOT NULL,
    tx_index INTEGER NOT NULL,
    tx_id TEXT NOT NULL,
    value BYTEA,
    PRIMARY KEY (deployment, key, block_no, tx_index),
    FOREIGN KEY (deployment, block_no) REFERENCES fabric_block (deployment, block_no)
);

CREATE INDEX IF NOT EXISTS fabric_version_tx ON fabric_version (deployment, key, tx_id);

CREATE TABLE IF NOT EXISTS fabric_current (
    deployment TEXT NOT NULL,
    key TEXT NOT NULL,
    value BYTEA NOT NULL,
    PRIMARY KEY (deployment, key)
);

CREATE TABLE IF NOT EXISTS fabric_operation (
    deployment TEXT NOT NULL,
    operation_key TEXT NOT NULL,
    data JSONB NOT NULL,
    PRIMARY KEY (deployment, operation_key)
);

CREATE TABLE IF NOT EXISTS centralized_registry (
    deployment_id TEXT PRIMARY KEY,
    revision BIGINT NOT NULL CHECK (revision > 0),
    snapshot JSONB NOT NULL
);

CREATE TABLE IF NOT EXISTS fabric_operation_leases (
    deployment TEXT NOT NULL,
    operation_key TEXT NOT NULL,
    claim_token UUID NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (deployment, operation_key)
);

CREATE TABLE IF NOT EXISTS operations (
    deployment_id TEXT NOT NULL,
    operation_key TEXT NOT NULL,
    operation_id TEXT NOT NULL UNIQUE,
    caller_msp_id TEXT NOT NULL,
    caller_fingerprint TEXT NOT NULL,
    method TEXT NOT NULL,
    tx_id TEXT NOT NULL,
    block_no BIGINT NOT NULL DEFAULT 0,
    block_hash TEXT NOT NULL DEFAULT '',
    transaction_index INTEGER,
    observed_peer TEXT,
    stage TEXT NOT NULL,
    status TEXT NOT NULL,
    validation_code TEXT,
    failure_code TEXT,
    payload_hash TEXT NOT NULL,
    request_json BYTEA,
    delivered BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (deployment_id, caller_msp_id, caller_fingerprint, method, operation_key)
);

CREATE TABLE IF NOT EXISTS registration_challenges (
    challenge_id TEXT PRIMARY KEY,
    deployment_id TEXT NOT NULL,
    challenge_sha256 TEXT NOT NULL,
    msp_id TEXT NOT NULL,
    certificate_sha256 TEXT NOT NULL,
    domain_id TEXT NOT NULL,
    subject_id TEXT NOT NULL,
    app_key_id TEXT NOT NULL,
    nonce TEXT NOT NULL UNIQUE,
    challenge_json JSONB NOT NULL,
    issued_at BIGINT NOT NULL,
    expires_at BIGINT NOT NULL,
    consumed BOOLEAN NOT NULL DEFAULT FALSE,
    consumed_by_operation_id TEXT,
    consumed_at BIGINT
);

CREATE TABLE IF NOT EXISTS recovery_challenges (
    challenge_id TEXT PRIMARY KEY,
    deployment_id TEXT NOT NULL,
    challenge_sha256 TEXT NOT NULL,
    domain_id TEXT NOT NULL,
    subject_id TEXT NOT NULL,
    account_commitment TEXT NOT NULL,
    old_msp_id TEXT NOT NULL,
    old_certificate_sha256 TEXT NOT NULL,
    new_msp_id TEXT NOT NULL,
    new_certificate_sha256 TEXT NOT NULL,
    expected_revision BIGINT NOT NULL,
    expected_key_version BIGINT NOT NULL,
    new_app_key_id TEXT NOT NULL,
    new_app_key_version BIGINT NOT NULL,
    nonce TEXT NOT NULL UNIQUE,
    challenge_json JSONB NOT NULL,
    issued_at BIGINT NOT NULL,
    expires_at BIGINT NOT NULL,
    consumed BOOLEAN NOT NULL DEFAULT FALSE,
    consumed_by_operation_id TEXT,
    consumed_at BIGINT
);

CREATE TABLE IF NOT EXISTS registration_submission_leases (
    challenge_id TEXT PRIMARY KEY REFERENCES registration_challenges(challenge_id) ON DELETE CASCADE,
    operation_id TEXT NOT NULL UNIQUE,
    payload_hash TEXT NOT NULL,
    claim_token UUID NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE IF NOT EXISTS challenges (
    deployment_id text NOT NULL,
    challenge_id text NOT NULL,
    actor text NOT NULL,
    task_id text NOT NULL,
    request_hash text NOT NULL,
    nonce text NOT NULL,
    audience text NOT NULL,
    issued_at bigint NOT NULL,
    expires_at bigint NOT NULL,
    consumed_at bigint,
    decision_id text,
    PRIMARY KEY (deployment_id, challenge_id),
    CHECK ((consumed_at IS NULL) = (decision_id IS NULL))
);
CREATE INDEX IF NOT EXISTS challenges_request_idx ON challenges (deployment_id, actor, task_id, request_hash, challenge_id);

CREATE TABLE IF NOT EXISTS trusted_contexts (
    deployment_id text NOT NULL,
    task_id text NOT NULL,
    context_version bigint NOT NULL,
    source_id text NOT NULL,
    observed_at bigint NOT NULL,
    risk_level text NOT NULL CHECK (risk_level IN ('NORMAL', 'ELEVATED', 'BLOCKED')),
    access_deadline bigint NOT NULL CHECK (access_deadline > observed_at),
    PRIMARY KEY (deployment_id, task_id)
);

CREATE TABLE IF NOT EXISTS gateway_prechecks (
    observation_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    deployment_id text NOT NULL,
    request_id text NOT NULL,
    observation jsonb NOT NULL
);
CREATE INDEX IF NOT EXISTS gateway_prechecks_request_idx
    ON gateway_prechecks (deployment_id, request_id, observation_id);

CREATE TABLE IF NOT EXISTS decisions (
    deployment_id text NOT NULL,
    decision_id text NOT NULL,
    challenge_id text NOT NULL,
    actor text NOT NULL,
    task_id text NOT NULL,
    decision_at timestamptz NOT NULL,
    payload jsonb NOT NULL,
    PRIMARY KEY (deployment_id, decision_id),
    UNIQUE (deployment_id, challenge_id),
    FOREIGN KEY (deployment_id, challenge_id) REFERENCES challenges (deployment_id, challenge_id)
);
CREATE INDEX IF NOT EXISTS decisions_task_idx ON decisions (deployment_id, actor, task_id, decision_at, decision_id);

CREATE INDEX IF NOT EXISTS decisions_task_history_idx ON decisions (deployment_id, task_id, decision_at, decision_id);

CREATE TABLE IF NOT EXISTS decision_evidence (
    deployment_id text NOT NULL,
    decision_id text NOT NULL,
    evidence jsonb NOT NULL,
    PRIMARY KEY (deployment_id, decision_id),
    FOREIGN KEY (deployment_id, decision_id) REFERENCES decisions (deployment_id, decision_id)
);

CREATE TABLE IF NOT EXISTS business_keys (
    deployment_id text NOT NULL,
    actor text NOT NULL,
    task_id text NOT NULL,
    action text NOT NULL,
    idempotency_key text NOT NULL,
    request_hash text NOT NULL,
    decision_id text,
    action_result jsonb,
    PRIMARY KEY (deployment_id, actor, task_id, action, idempotency_key),
    CHECK ((decision_id IS NULL) = (action_result IS NULL)),
    FOREIGN KEY (deployment_id, decision_id) REFERENCES decisions (deployment_id, decision_id)
        DEFERRABLE INITIALLY DEFERRED
);

CREATE TABLE IF NOT EXISTS reconciliation_cases (
    deployment_id text NOT NULL,
    case_id text NOT NULL,
    actor text NOT NULL,
    task_id text NOT NULL,
    action text NOT NULL,
    idempotency_key text NOT NULL,
    payload jsonb NOT NULL,
    next_audit_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (deployment_id, case_id),
    UNIQUE (deployment_id, actor, task_id, action, idempotency_key)
);

CREATE INDEX IF NOT EXISTS reconciliation_cases_audit_due ON reconciliation_cases (deployment_id, next_audit_at, case_id);

CREATE TABLE IF NOT EXISTS reconciliation_audits (
    deployment_id text NOT NULL,
    case_id text NOT NULL,
    check_no bigint NOT NULL CHECK (check_no > 0),
    payload jsonb NOT NULL,
    PRIMARY KEY (deployment_id, case_id, check_no)
);

CREATE TABLE IF NOT EXISTS reconciliation_outbox (
    deployment_id text NOT NULL,
    case_id text NOT NULL,
    check_no bigint NOT NULL CHECK (check_no > 0),
    receipt jsonb NOT NULL,
    lease_token text,
    lease_deadline timestamptz,
    delivered_at timestamptz,
    last_attempted_at TIMESTAMPTZ,
    PRIMARY KEY (deployment_id, case_id, check_no),
    FOREIGN KEY (deployment_id, case_id, check_no) REFERENCES reconciliation_audits (deployment_id, case_id, check_no),
    CHECK ((lease_token IS NULL) = (lease_deadline IS NULL))
);

CREATE TABLE IF NOT EXISTS grant_outbox (
    deployment_id TEXT NOT NULL,
    recipient TEXT NOT NULL,
    grant_id TEXT NOT NULL,
    package_json BYTEA NOT NULL,
    package_digest TEXT NOT NULL,
    tx_id TEXT NOT NULL,
    block_no BIGINT NOT NULL,
    created_at BIGINT NOT NULL,
    PRIMARY KEY (deployment_id, recipient, grant_id)
);

CREATE TABLE IF NOT EXISTS wallet_receipts (
    deployment_id TEXT NOT NULL,
    recipient TEXT NOT NULL,
    grant_id TEXT NOT NULL,
    package_json BYTEA NOT NULL,
    package_digest TEXT NOT NULL,
    received_at BIGINT NOT NULL,
    PRIMARY KEY (deployment_id, recipient, grant_id)
);

CREATE TABLE IF NOT EXISTS client_actions (
    deployment_id text NOT NULL,
    actor text NOT NULL,
    task_id text NOT NULL,
    action text NOT NULL,
    idempotency_key text NOT NULL,
    payload jsonb NOT NULL,
    PRIMARY KEY (deployment_id, actor, task_id, action, idempotency_key)
);

CREATE TABLE IF NOT EXISTS certification_outbox (
    deployment_id TEXT NOT NULL,
    domain_id TEXT NOT NULL,
    certification_id TEXT NOT NULL,
    recipient TEXT NOT NULL,
    cert_jws TEXT NOT NULL,
    cert_digest TEXT NOT NULL,
    root_key_version BIGINT NOT NULL,
    tx_id TEXT NOT NULL,
    block_no BIGINT NOT NULL,
    created_at BIGINT NOT NULL,
    PRIMARY KEY (deployment_id, domain_id, certification_id, recipient)
);

CREATE TABLE IF NOT EXISTS certification_receipts (
    deployment_id TEXT NOT NULL,
    domain_id TEXT NOT NULL,
    certification_id TEXT NOT NULL,
    recipient TEXT NOT NULL,
    cert_jws TEXT NOT NULL,
    cert_digest TEXT NOT NULL,
    received_at BIGINT NOT NULL,
    PRIMARY KEY (deployment_id, domain_id, certification_id, recipient)
);
