DROP INDEX IF EXISTS idx_octo_inbox_progress_seq;
DROP INDEX IF EXISTS idx_octo_inbox_ack_digest;
DROP INDEX IF EXISTS idx_octo_inbox_team_claim;
ALTER TABLE octo_message_inbox DROP COLUMN IF EXISTS reply_plan_state;
ALTER TABLE octo_message_inbox DROP COLUMN IF EXISTS team_claim_id;
ALTER TABLE octo_message_inbox DROP COLUMN IF EXISTS ack_digest;
ALTER TABLE octo_message_inbox DROP COLUMN IF EXISTS progress_seq;
