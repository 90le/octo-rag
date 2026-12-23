-- Isolated schema symmetry check only. Production recovery also requires the file objects.
DROP TABLE octo_workspace_writes;
DROP INDEX idx_workspace_heads_scope_tenant;
DROP TABLE octo_workspace_usage;
