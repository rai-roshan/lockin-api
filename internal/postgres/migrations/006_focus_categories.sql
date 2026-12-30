CREATE TABLE focus_categories (
    owner_id uuid NOT NULL REFERENCES users,
    id uuid NOT NULL,
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 80),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    archived_at timestamptz,
    PRIMARY KEY (owner_id, id)
);

CREATE UNIQUE INDEX focus_category_active_name
    ON focus_categories(owner_id, lower(name)) WHERE archived_at IS NULL;

ALTER TABLE focus_sessions ADD COLUMN category_id uuid;
ALTER TABLE focus_sessions ADD CONSTRAINT focus_session_category
    FOREIGN KEY(owner_id, category_id) REFERENCES focus_categories(owner_id, id);

CREATE INDEX focus_session_category_history
    ON focus_sessions(owner_id, category_id, started_at DESC, id DESC);
