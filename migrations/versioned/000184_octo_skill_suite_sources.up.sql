-- Additive. Empty means no suite ownership. Preserve existing manual selections.
ALTER TABLE octo_skill_grants ADD COLUMN suite_sources TEXT NOT NULL DEFAULT '';
