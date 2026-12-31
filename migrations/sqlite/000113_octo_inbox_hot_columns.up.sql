ALTER TABLE octo_message_inbox ADD COLUMN progress_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE octo_message_inbox ADD COLUMN ack_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE octo_message_inbox ADD COLUMN team_claim_id TEXT NOT NULL DEFAULT '';
ALTER TABLE octo_message_inbox ADD COLUMN reply_plan_state TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_octo_inbox_team_claim
    ON octo_message_inbox (tenant_id, channel_id, state, team_claim_id);
CREATE INDEX IF NOT EXISTS idx_octo_inbox_ack_digest
    ON octo_message_inbox (tenant_id, channel_id, state, ack_digest);
CREATE INDEX IF NOT EXISTS idx_octo_inbox_progress_seq
    ON octo_message_inbox (tenant_id, channel_id, state, progress_seq);
