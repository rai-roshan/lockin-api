-- Breaks taken during a focus session. 'extended' is reserved for later use.
CREATE TABLE focus_session_metadata (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    focus_session_id bigint NOT NULL REFERENCES focus_sessions(server_id) ON DELETE CASCADE,
    type text NOT NULL CHECK (type IN ('break', 'extended')),
    start_time timestamptz NOT NULL,
    duration_seconds integer NOT NULL CHECK (duration_seconds > 0),
    UNIQUE (focus_session_id, start_time)
);
