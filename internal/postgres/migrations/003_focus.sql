CREATE TABLE focus_sessions (
    owner_id uuid NOT NULL REFERENCES users, id uuid NOT NULL,
    name text NOT NULL, started_at timestamptz NOT NULL, ended_at timestamptz NOT NULL,
    duration_seconds integer NOT NULL,
    PRIMARY KEY(owner_id, id), CHECK (ended_at > started_at)
);
CREATE INDEX focus_session_times ON focus_sessions(owner_id, started_at, ended_at);
CREATE TABLE session_events (
    owner_id uuid NOT NULL, id uuid NOT NULL, session_id uuid NOT NULL,
    sequence integer NOT NULL, payload jsonb NOT NULL,
    PRIMARY KEY(owner_id, id), UNIQUE(owner_id, session_id, sequence),
    FOREIGN KEY(owner_id, session_id) REFERENCES focus_sessions(owner_id,id)
);
