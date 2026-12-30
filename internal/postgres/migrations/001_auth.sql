CREATE TABLE users(id uuid PRIMARY KEY DEFAULT gen_random_uuid(), display_name text, email text, created_at timestamptz NOT NULL DEFAULT now());
CREATE TABLE auth_identities(issuer text NOT NULL, subject text NOT NULL, user_id uuid NOT NULL REFERENCES users DEFERRABLE INITIALLY DEFERRED, PRIMARY KEY(issuer,subject));
CREATE TABLE logins(id uuid PRIMARY KEY DEFAULT gen_random_uuid(), user_id uuid NOT NULL REFERENCES users, installation uuid NOT NULL, device_key text NOT NULL, active boolean NOT NULL DEFAULT true, access_hash bytea UNIQUE NOT NULL, refresh_hash bytea UNIQUE NOT NULL, access_until timestamptz NOT NULL, refresh_until timestamptz NOT NULL);
CREATE UNIQUE INDEX one_active_login ON logins(user_id) WHERE active;
CREATE TABLE challenges(id uuid PRIMARY KEY DEFAULT gen_random_uuid(), installation uuid NOT NULL, device_key text NOT NULL, nonce text NOT NULL, expires timestamptz NOT NULL, consumed boolean NOT NULL DEFAULT false, attempt uuid, fingerprint bytea, ciphertext bytea, retry_until timestamptz, login_id uuid REFERENCES logins);
CREATE TABLE proofs(device_key text NOT NULL,jti text NOT NULL, expires timestamptz NOT NULL, PRIMARY KEY(device_key,jti));
