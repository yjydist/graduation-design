CREATE SEQUENCE IF NOT EXISTS account_revision_seq AS BIGINT;

CREATE TABLE IF NOT EXISTS accounts (
    deployment_id TEXT NOT NULL,
    domain_id TEXT NOT NULL CHECK (domain_id IN ('A', 'B', 'C')),
    username TEXT NOT NULL,
    subject_id TEXT NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('ADMIN', 'BUYER', 'AUDITOR')),
    management_msp_id TEXT NOT NULL,
    management_fingerprint TEXT NOT NULL,
    password_hash BYTEA NOT NULL,
    auth_revision BIGINT NOT NULL DEFAULT nextval('account_revision_seq') UNIQUE,
    PRIMARY KEY (deployment_id, domain_id, username)
);

CREATE TABLE IF NOT EXISTS sessions (
    deployment_id TEXT NOT NULL,
    domain_id TEXT NOT NULL,
    username TEXT NOT NULL,
    session_digest BYTEA NOT NULL CHECK (octet_length(session_digest) = 32),
    expires_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (deployment_id, domain_id, session_digest),
    FOREIGN KEY (deployment_id, domain_id, username)
        REFERENCES accounts (deployment_id, domain_id, username) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS sessions_account ON sessions (deployment_id, domain_id, username);

CREATE TABLE IF NOT EXISTS mcp_tokens (
    deployment_id TEXT NOT NULL,
    domain_id TEXT NOT NULL,
    token_id TEXT NOT NULL,
    token_digest BYTEA NOT NULL CHECK (octet_length(token_digest) = 32),
    issuer_id TEXT NOT NULL,
    issuer_role TEXT NOT NULL CHECK (issuer_role IN ('ADMIN', 'BUYER', 'AUDITOR')),
    issuer_revision BIGINT NOT NULL,
    subject_did TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('USER', 'ACTOR')),
    scopes TEXT[] NOT NULL CHECK (cardinality(scopes) > 0),
    assistant BOOLEAN NOT NULL DEFAULT FALSE CHECK (NOT assistant OR kind = 'USER'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ,
    PRIMARY KEY (deployment_id, domain_id, token_id),
    UNIQUE (deployment_id, domain_id, token_digest)
);
-- Existing assistant rows without a session binding are no longer accepted.
ALTER TABLE mcp_tokens ADD COLUMN IF NOT EXISTS assistant_session_digest BYTEA
    CHECK (assistant_session_digest IS NULL OR (assistant AND octet_length(assistant_session_digest) = 32));

CREATE INDEX IF NOT EXISTS mcp_tokens_active_assistant_session
    ON mcp_tokens (deployment_id, domain_id, assistant_session_digest)
    WHERE assistant_session_digest IS NOT NULL AND revoked_at IS NULL;

CREATE INDEX IF NOT EXISTS mcp_tokens_issuer ON mcp_tokens (deployment_id, domain_id, issuer_id, issuer_role, created_at DESC)
    WHERE NOT assistant;

CREATE TABLE IF NOT EXISTS tool_traces (
    trace_id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    deployment_id TEXT NOT NULL,
    domain_id TEXT NOT NULL,
    subject_did TEXT NOT NULL,
    principal_kind TEXT NOT NULL CHECK (principal_kind IN ('USER', 'ACTOR')),
    tool TEXT NOT NULL,
    task_id TEXT,
    run_id TEXT,
    started_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    finished_at TIMESTAMPTZ,
    code TEXT NOT NULL DEFAULT 'STARTED'
);
CREATE INDEX IF NOT EXISTS tool_traces_run ON tool_traces (deployment_id, domain_id, run_id, trace_id);

CREATE TABLE IF NOT EXISTS catalog (
    deployment_id TEXT NOT NULL,
    product_id TEXT NOT NULL,
    unit_price_minor BIGINT NOT NULL CHECK (unit_price_minor > 0),
    PRIMARY KEY (deployment_id, product_id)
);

CREATE TABLE IF NOT EXISTS quotes (
    deployment_id TEXT NOT NULL,
    quote_id TEXT NOT NULL,
    actor TEXT NOT NULL,
    task_id TEXT NOT NULL,
    decision_id TEXT NOT NULL,
    payload JSONB NOT NULL,
    PRIMARY KEY (deployment_id, quote_id),
    UNIQUE (deployment_id, decision_id)
);

CREATE TABLE IF NOT EXISTS orders (
    deployment_id TEXT NOT NULL,
    order_id TEXT NOT NULL,
    quote_id TEXT NOT NULL,
    actor TEXT NOT NULL,
    task_id TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    decision_id TEXT NOT NULL,
    payload JSONB NOT NULL,
    PRIMARY KEY (deployment_id, order_id),
    UNIQUE (deployment_id, actor, task_id, idempotency_key),
    UNIQUE (deployment_id, decision_id),
    FOREIGN KEY (deployment_id, quote_id) REFERENCES quotes (deployment_id, quote_id)
);

CREATE TABLE IF NOT EXISTS drafts (
    deployment_id TEXT NOT NULL,
    owner TEXT NOT NULL,
    draft_id TEXT NOT NULL,
    version BIGINT NOT NULL CHECK (version > 0),
    terms JSONB NOT NULL,
    PRIMARY KEY (deployment_id, owner, draft_id)
);

CREATE TABLE IF NOT EXISTS runs (
    deployment_id TEXT NOT NULL,
    owner TEXT NOT NULL,
    run_id TEXT NOT NULL,
    draft_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    stage TEXT NOT NULL,
    details JSONB NOT NULL,
    lease_id UUID,
    leased_until TIMESTAMPTZ,
    PRIMARY KEY (deployment_id, owner, run_id),
    UNIQUE (deployment_id, owner, draft_id),
    UNIQUE (deployment_id, task_id),
    FOREIGN KEY (deployment_id, owner, draft_id) REFERENCES drafts (deployment_id, owner, draft_id)
);
CREATE INDEX IF NOT EXISTS runs_owner_confirmation ON runs
    (deployment_id, owner, (COALESCE((details->>'confirmedAt')::bigint,0)) DESC, run_id DESC);

ALTER TABLE runs ADD COLUMN IF NOT EXISTS last_claimed_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP;

CREATE TABLE IF NOT EXISTS dispatches (
    deployment_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    actor TEXT NOT NULL,
    grant_id TEXT NOT NULL,
    phase TEXT NOT NULL CHECK (phase IN ('DELEGATE', 'EXECUTE', 'REASSIGN')),
    status TEXT NOT NULL CHECK (status IN ('QUEUED', 'CLAIMED', 'COMPLETED')),
    run_details JSONB NOT NULL,
    token_id TEXT,
    lease_id UUID,
    leased_until TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (deployment_id, run_id, grant_id, phase)
);

DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'dispatches'::regclass AND conname = 'dispatches_phase_check'
            AND pg_get_constraintdef(oid) NOT LIKE '%REASSIGN%'
    ) THEN
        ALTER TABLE dispatches DROP CONSTRAINT dispatches_phase_check,
            ADD CONSTRAINT dispatches_phase_check CHECK (phase IN ('DELEGATE', 'EXECUTE', 'REASSIGN'));
    END IF;
END $$;

ALTER TABLE dispatches ADD COLUMN IF NOT EXISTS execution_retired BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE dispatches ADD COLUMN IF NOT EXISTS available_at TIMESTAMPTZ NOT NULL DEFAULT '-infinity';
ALTER TABLE dispatches ADD COLUMN IF NOT EXISTS last_claimed_at TIMESTAMPTZ NOT NULL DEFAULT '-infinity';
ALTER TABLE dispatches ADD COLUMN IF NOT EXISTS retry_round BIGINT NOT NULL DEFAULT 1 CHECK (retry_round>0);
ALTER TABLE dispatches ADD COLUMN IF NOT EXISTS failed_attempts INTEGER NOT NULL DEFAULT 0 CHECK (failed_attempts BETWEEN 0 AND 3);
ALTER TABLE dispatches ADD COLUMN IF NOT EXISTS last_failure TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS dispatches_expired_leases ON dispatches (deployment_id, actor, leased_until)
    WHERE status='CLAIMED';

ALTER TABLE dispatches ADD COLUMN IF NOT EXISTS order_recovery_done BOOLEAN NOT NULL DEFAULT FALSE;

CREATE INDEX IF NOT EXISTS dispatches_order_recovery ON dispatches (deployment_id, run_id, grant_id)
    WHERE phase='EXECUTE' AND NOT order_recovery_done;

CREATE INDEX IF NOT EXISTS dispatches_actor_queue ON dispatches (deployment_id, actor, status, created_at);

CREATE INDEX IF NOT EXISTS orders_by_task ON orders (deployment_id, task_id);

CREATE TABLE IF NOT EXISTS interactive_tasks (
    deployment_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    PRIMARY KEY (deployment_id, task_id)
);

CREATE TABLE IF NOT EXISTS reassignment_requests (
    deployment_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    request_key TEXT NOT NULL,
    details JSONB NOT NULL,
    delivered_grant_id TEXT,
    PRIMARY KEY (deployment_id, run_id)
);

CREATE TABLE IF NOT EXISTS retired_dispatches (
    deployment_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    grant_id TEXT NOT NULL,
    replacement_grant_id TEXT NOT NULL,
    PRIMARY KEY (deployment_id, run_id, grant_id)
);

CREATE TABLE IF NOT EXISTS grant_controls (
    deployment_id TEXT NOT NULL,
    owner TEXT NOT NULL,
    run_id TEXT NOT NULL,
    request_key TEXT NOT NULL,
    receipt JSONB NOT NULL,
    PRIMARY KEY (deployment_id, owner, run_id, request_key),
    FOREIGN KEY (deployment_id, owner, run_id) REFERENCES runs (deployment_id, owner, run_id)
);

CREATE INDEX IF NOT EXISTS grant_controls_pending ON grant_controls (deployment_id, owner, run_id, request_key)
    WHERE receipt->>'Run' IS NULL AND receipt->>'Failure' IS NULL;

CREATE TABLE IF NOT EXISTS operation_proposals (
    deployment_id TEXT NOT NULL,
    domain_id TEXT NOT NULL CHECK (domain_id IN ('A','B','C')),
    proposal_id TEXT NOT NULL,
    owner TEXT NOT NULL,
    owner_role TEXT NOT NULL,
    account_revision BIGINT NOT NULL,
    session_digest BYTEA NOT NULL CHECK (octet_length(session_digest)=32),
    request_token_id TEXT NOT NULL,
    terms JSONB NOT NULL,
    version BIGINT NOT NULL DEFAULT 1 CHECK (version>0),
    request_key TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    admitted_at TIMESTAMPTZ,
    lease_id TEXT,
    leased_until TIMESTAMPTZ,
    receipt JSONB,
    PRIMARY KEY (deployment_id,domain_id,proposal_id),
    CHECK ((lease_id IS NULL)=(leased_until IS NULL)),
    CHECK (admitted_at IS NOT NULL OR (lease_id IS NULL AND receipt IS NULL)),
    CHECK (receipt IS NULL OR lease_id IS NULL)
);
CREATE INDEX IF NOT EXISTS operation_proposals_request
    ON operation_proposals (deployment_id,domain_id,request_token_id);
ALTER TABLE operation_proposals ADD COLUMN IF NOT EXISTS presented_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS operation_proposals_session
    ON operation_proposals (deployment_id,domain_id,session_digest,presented_at DESC) WHERE presented_at IS NOT NULL;

CREATE TABLE IF NOT EXISTS dispatch_retry_admissions (
    deployment_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    request_key TEXT NOT NULL,
    target JSONB NOT NULL,
    PRIMARY KEY (deployment_id,run_id,request_key)
);

CREATE TABLE IF NOT EXISTS run_dispatch_progress (
    deployment_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    actor TEXT NOT NULL,
    grant_id TEXT NOT NULL,
    observed_at TIMESTAMPTZ NOT NULL,
    progress JSONB NOT NULL,
    PRIMARY KEY (deployment_id,run_id,actor,grant_id)
);
