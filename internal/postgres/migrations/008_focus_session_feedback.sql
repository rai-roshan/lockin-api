CREATE TABLE focus_session_feedback (
    owner_id uuid NOT NULL,
    session_id uuid NOT NULL,
    mood text NOT NULL CHECK (mood IN ('neutral', 'good', 'great')),
    submitted_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (owner_id, session_id),
    FOREIGN KEY (owner_id, session_id) REFERENCES focus_sessions(owner_id, id) ON DELETE CASCADE
);
