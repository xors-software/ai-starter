-- Audit trail for file operations. Used for GDPR compliance and debugging.
-- Append-only — rows are never updated or deleted except by retention policy.

CREATE TABLE file_audit_log (
    id           BIGSERIAL   PRIMARY KEY,
    user_id      TEXT        NOT NULL,
    file_path    TEXT        NOT NULL,
    operation    TEXT        NOT NULL,
    performed_by TEXT        NOT NULL DEFAULT 'system',
    details      JSONB,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_file_audit_user_id ON file_audit_log (user_id);
CREATE INDEX idx_file_audit_created_at ON file_audit_log (created_at);
