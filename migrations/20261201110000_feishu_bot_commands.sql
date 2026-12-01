CREATE TABLE feishu_command_admin (
    app_id TEXT NOT NULL,
    open_id TEXT NOT NULL,
    PRIMARY KEY(app_id, open_id)
);
CREATE TABLE feishu_command_event (
    app_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    message_id TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY(app_id, event_id),
    UNIQUE(app_id, message_id)
);
