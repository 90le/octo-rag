-- Additive only. Existing application images ignore progress_seq, ack_digest, team_claim_id, and reply_plan_state;
-- defaults (0 / '') preserve legacy rows whose metadata lives in input JSON.
ALTER TABLE octo_message_inbox ADD COLUMN IF NOT EXISTS progress_seq BIGINT NOT NULL DEFAULT 0;
ALTER TABLE octo_message_inbox ADD COLUMN IF NOT EXISTS ack_digest VARCHAR(128) NOT NULL DEFAULT '';
ALTER TABLE octo_message_inbox ADD COLUMN IF NOT EXISTS team_claim_id VARCHAR(128) NOT NULL DEFAULT '';
ALTER TABLE octo_message_inbox ADD COLUMN IF NOT EXISTS reply_plan_state VARCHAR(32) NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_octo_inbox_team_claim
    ON octo_message_inbox (tenant_id, channel_id, state, team_claim_id);
CREATE INDEX IF NOT EXISTS idx_octo_inbox_ack_digest
    ON octo_message_inbox (tenant_id, channel_id, state, ack_digest);
CREATE INDEX IF NOT EXISTS idx_octo_inbox_progress_seq
    ON octo_message_inbox (tenant_id, channel_id, state, progress_seq);
