ALTER TABLE logins ADD COLUMN absolute_until timestamptz;
UPDATE logins SET absolute_until = refresh_until + interval '60 days';
ALTER TABLE logins ALTER COLUMN absolute_until SET NOT NULL,
                   ALTER COLUMN absolute_until SET DEFAULT (now() + interval '90 days');

CREATE TABLE spent_refresh_tokens (
    token_hash bytea PRIMARY KEY,
    login_id uuid NOT NULL REFERENCES logins(id),
    attempt uuid NOT NULL,
    successor_hash bytea NOT NULL,
    response bytea,
    retry_until timestamptz NOT NULL
);
