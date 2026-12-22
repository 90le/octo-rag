-- Additive. Existing deliveries and all legacy channel policies remain unchanged.
CREATE TABLE octo_original_pickups (
    id TEXT PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    channel_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    source_message_id TEXT NOT NULL,
    file_key TEXT NOT NULL,
    client_msg_no TEXT NOT NULL,
    snapshot TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    UNIQUE(tenant_id, channel_id, source_message_id, file_key)
);
CREATE INDEX octo_original_pickups_expiry ON octo_original_pickups(expires_at);
CREATE TABLE octo_original_pickup_users (
    pickup_id TEXT NOT NULL REFERENCES octo_original_pickups(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL,
    native_uid TEXT NOT NULL,
    streamed BIGINT NOT NULL DEFAULT 0 CHECK (streamed >= 0),
    tail_from BIGINT CHECK (tail_from >= 0),
    confirmed_at TIMESTAMPTZ,
    PRIMARY KEY (pickup_id,user_id),
    UNIQUE(pickup_id,native_uid)
);
