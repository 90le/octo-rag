-- Isolated test teardown only. A production rollback retains revisions and revocations.
ALTER TABLE octo_expert_policies DROP COLUMN external_revision;
DROP TABLE octo_relay_target_revisions;
