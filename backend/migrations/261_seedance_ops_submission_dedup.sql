CREATE UNIQUE INDEX IF NOT EXISTS ops_error_logs_upstream_task_submit_request_id_uidx
    ON ops_error_logs (request_id) WHERE error_source = 'upstream_task_submit';
