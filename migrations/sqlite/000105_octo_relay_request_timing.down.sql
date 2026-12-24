-- Schema symmetry only; production recovery uses the pre-switch restore point.
DROP INDEX IF EXISTS octo_relay_turns_wait_confirmed;
DROP INDEX IF EXISTS octo_relay_claims_confirmed;
ALTER TABLE octo_relay_turns
    DROP COLUMN confirmed_at;
ALTER TABLE octo_relay_turns
    DROP COLUMN wait_seconds;
ALTER TABLE octo_relay_claims
    DROP COLUMN confirmed_at;
