-- When the person signed in with Google. A renewed session keeps the date, so renewing can't keep one
-- sign-in alive forever.
ALTER TABLE sessions ADD COLUMN signed_in_at timestamptz;
UPDATE sessions SET signed_in_at = created_at;
ALTER TABLE sessions ALTER COLUMN signed_in_at SET NOT NULL,
                     ALTER COLUMN signed_in_at SET DEFAULT now();
