-- Metadata for PutObject. Volume servers hold the bytes; these tables hold
-- the object record. A row in objects exists only after the full body is stored.

CREATE TABLE buckets (
    name TEXT PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE objects (
    bucket TEXT NOT NULL REFERENCES buckets (name),
    key TEXT COLLATE "C" NOT NULL,
    size BIGINT NOT NULL,
    etag TEXT NOT NULL,
    content_type TEXT NOT NULL,
    content_disposition TEXT NOT NULL DEFAULT '',
    content_encoding TEXT NOT NULL DEFAULT '',
    content_language TEXT NOT NULL DEFAULT '',
    cache_control TEXT NOT NULL DEFAULT '',
    expires TEXT NOT NULL DEFAULT '',
    website_redirect TEXT NOT NULL DEFAULT '',
    storage_class TEXT NOT NULL DEFAULT 'STANDARD',
    user_metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    tags JSONB NOT NULL DEFAULT '{}'::jsonb,
    checksum_sha256 TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (bucket, key)
);

-- One SeaweedFS file id per slice of the object, in order.
CREATE TABLE chunks (
    bucket TEXT NOT NULL,
    key TEXT COLLATE "C" NOT NULL,
    idx INTEGER NOT NULL,
    fid TEXT NOT NULL,
    byte_offset BIGINT NOT NULL,
    size BIGINT NOT NULL,
    PRIMARY KEY (bucket, key, idx),
    FOREIGN KEY (bucket, key) REFERENCES objects (bucket, key) ON DELETE CASCADE
);

-- File ids uploaded to a volume server and not yet referenced by an object.
CREATE TABLE pending_blobs (
    fid TEXT PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- File ids whose object row no longer points at them. Safe to DELETE on the volume.
CREATE TABLE garbage_blobs (
    fid TEXT PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
