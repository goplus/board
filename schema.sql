-- Provision a fresh database. Never claim datasets created by the prototype.
CREATE TABLE IF NOT EXISTS board_datasets (
    id text PRIMARY KEY,
    owner_id bigint NOT NULL CHECK (owner_id > 0),
    title text NOT NULL,
    unit text NOT NULL,
    series text[] NOT NULL CHECK (cardinality(series) BETWEEN 1 AND 64),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX IF NOT EXISTS board_owned ON board_datasets (owner_id, id);

CREATE TABLE IF NOT EXISTS board_tokens (
    id text PRIMARY KEY,
    dataset_id text NOT NULL REFERENCES board_datasets(id),
    label text NOT NULL,
    digest bytea NOT NULL CHECK (octet_length(digest) = 32),
    can_insert boolean NOT NULL,
    rewrite text NOT NULL CHECK (rewrite IN ('none', 'recent', 'all')),
    can_delete boolean NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz,
    revoked_at timestamptz,
    CHECK (can_insert OR rewrite <> 'none' OR can_delete),
    CHECK (NOT (can_insert AND can_delete) OR rewrite = 'all')
);
CREATE INDEX IF NOT EXISTS board_credentials ON board_tokens (dataset_id, created_at DESC);

CREATE TABLE IF NOT EXISTS board_points (
    dataset_id text NOT NULL REFERENCES board_datasets(id),
    x text COLLATE "C" NOT NULL,
    seq bigint GENERATED ALWAYS AS IDENTITY,
    sort_order bigint,
    y jsonb NOT NULL, -- [] marks a deleted point. A live tuple always has at least one slot.
    meta jsonb NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (dataset_id, x)
);
CREATE INDEX IF NOT EXISTS board_latest ON board_points (dataset_id, (COALESCE(sort_order, seq)), x);
