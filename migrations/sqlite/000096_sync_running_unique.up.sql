-- Do not choose a winner among live jobs. Drain or reconcile conflicts before upgrading.
CREATE UNIQUE INDEX idx_sync_logs_one_running
    ON sync_logs (data_source_id) WHERE status = 'running';
