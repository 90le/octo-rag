-- Additive. Receipts stay in octo_file_deliveries. Do not store URLs or bytes.
CREATE TABLE octo_original_batches (
    tenant_id BIGINT NOT NULL,
    channel_id TEXT NOT NULL,
    source_message_id TEXT NOT NULL,
    root_message_id TEXT NOT NULL,
    active_message_id TEXT NOT NULL,
    manifest_hash TEXT NOT NULL,
    manifest TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (tenant_id, channel_id, source_message_id)
);
CREATE INDEX idx_octo_original_batches_root ON octo_original_batches(tenant_id, channel_id, root_message_id);
