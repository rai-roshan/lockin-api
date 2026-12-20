DROP INDEX focus_session_category_history;

ALTER TABLE focus_sessions
    ALTER COLUMN completion_reason SET NOT NULL,
    ALTER COLUMN start_event_id SET NOT NULL,
    ALTER COLUMN end_event_id SET NOT NULL,
    ALTER COLUMN event_fingerprint SET NOT NULL,
    ADD CONSTRAINT focus_session_completion_reason_check
        CHECK (completion_reason IN ('end', 'finish_early')),
    ADD CONSTRAINT focus_session_duration_range
        CHECK (duration_seconds BETWEEN 60 AND 86400);
