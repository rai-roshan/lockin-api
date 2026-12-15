ALTER TABLE focus_sessions
    ADD COLUMN completion_reason text,
    ADD COLUMN start_event_id uuid,
    ADD COLUMN end_event_id uuid,
    ADD COLUMN event_fingerprint bytea;

UPDATE focus_sessions s SET
    completion_reason = terminal.payload->>'action',
    start_event_id = started.id,
    end_event_id = terminal.id,
    event_fingerprint = sha256(convert_to('v1:' || jsonb_build_array(started.payload, terminal.payload)::text, 'UTF8'))
FROM session_events started JOIN session_events terminal
    ON started.owner_id=terminal.owner_id AND started.session_id=terminal.session_id
WHERE started.sequence=1 AND terminal.sequence=2
    AND s.owner_id=started.owner_id AND s.id=started.session_id;

CREATE INDEX focus_start_event ON focus_sessions(owner_id, start_event_id);
CREATE INDEX focus_end_event ON focus_sessions(owner_id, end_event_id);
CREATE INDEX focus_history_page ON focus_sessions(owner_id, started_at DESC, id DESC);
