ALTER TABLE focus_sessions DROP CONSTRAINT focus_sessions_check;
ALTER TABLE focus_sessions ADD CONSTRAINT focus_session_end_at_or_after_start CHECK (ended_at >= started_at);
