CREATE TABLE sessions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users,
    installation_id uuid NOT NULL,
    token_hash bytea UNIQUE NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);
CREATE INDEX sessions_device ON sessions(user_id, installation_id);
CREATE INDEX sessions_expiry ON sessions(expires_at);

DROP TABLE spent_refresh_tokens;
DROP TABLE challenges;
DROP TABLE proofs;
DROP TABLE logins;
