-- Nullable, inert by default. Old targets remain unchanged.
ALTER TABLE octo_relay_targets ADD COLUMN rule_json TEXT;
