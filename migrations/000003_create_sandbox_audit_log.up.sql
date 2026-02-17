-- Audit trail for sandbox lifecycle events.
-- Used for debugging, billing, and compliance reporting.

CREATE TABLE sandbox_audit_log (
    id              BIGSERIAL   PRIMARY KEY,
    sandbox_id      TEXT        NOT NULL,
    user_id         TEXT        NOT NULL,
    conversation_id TEXT        NOT NULL,
    event           TEXT        NOT NULL,
    details         JSONB,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_sandbox_audit_sandbox_id ON sandbox_audit_log (sandbox_id);
CREATE INDEX idx_sandbox_audit_user_id ON sandbox_audit_log (user_id);
CREATE INDEX idx_sandbox_audit_created_at ON sandbox_audit_log (created_at);
