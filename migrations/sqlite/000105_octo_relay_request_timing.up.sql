-- Additive. Zero keeps the pre-upgrade absolute deadline for existing rows
-- and permits an older image to continue reading them during a rolling switch.
ALTER TABLE octo_relay_claims
    ADD COLUMN confirmed_at BIGINT NOT NULL DEFAULT 0 CHECK (confirmed_at >= 0);
ALTER TABLE octo_relay_turns
    ADD COLUMN wait_seconds BIGINT NOT NULL DEFAULT 0 CHECK (wait_seconds >= 0);
ALTER TABLE octo_relay_turns
    ADD COLUMN confirmed_at BIGINT NOT NULL DEFAULT 0 CHECK (confirmed_at >= 0);

CREATE INDEX octo_relay_claims_confirmed
    ON octo_relay_claims(tenant_id, target_id, revision, receipt, confirmed_at);
CREATE INDEX octo_relay_turns_wait_confirmed
    ON octo_relay_turns(tenant_id, state, confirmed_at)
    WHERE state IN ('waiting', 'ready');
