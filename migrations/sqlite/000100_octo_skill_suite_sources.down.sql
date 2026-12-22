-- For isolated migration checks only. Removing provenance cannot undo a grant.
ALTER TABLE octo_skill_grants DROP COLUMN suite_sources;
