-- Tracks user files stored in cloud object storage.
-- Primary access pattern: list files by user, look up by storage key during sync.

CREATE TABLE file_metadata (
    id              BIGSERIAL   PRIMARY KEY,
    user_id         TEXT        NOT NULL,
    file_path       TEXT        NOT NULL,
    storage_backend TEXT        NOT NULL,
    storage_key     TEXT        NOT NULL,
    size_bytes      BIGINT      NOT NULL DEFAULT 0,
    content_hash    TEXT        NOT NULL DEFAULT '',
    archived_at     TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT uq_user_file UNIQUE (user_id, file_path)
);

-- storage_key lookups during sync-back.
CREATE INDEX idx_file_metadata_storage_key ON file_metadata (storage_key);

-- Data retention: find files not updated recently.
CREATE INDEX idx_file_metadata_updated_at ON file_metadata (updated_at);

-- Archive queries.
CREATE INDEX idx_file_metadata_archived ON file_metadata (archived_at) WHERE archived_at IS NOT NULL;
