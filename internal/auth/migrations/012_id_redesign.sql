-- Step 1: Users bigint surrogate
CREATE SEQUENCE users_int_id_seq AS bigint;
ALTER TABLE users ADD COLUMN int_id bigint DEFAULT nextval('users_int_id_seq') UNIQUE NOT NULL;
ALTER SEQUENCE users_int_id_seq OWNED BY users.int_id;

-- Step 2: Focus sessions — add new columns (old columns stay for backfill joins)
CREATE SEQUENCE focus_sessions_server_id_seq AS bigint;
ALTER TABLE focus_sessions ADD COLUMN server_id bigint DEFAULT nextval('focus_sessions_server_id_seq') UNIQUE NOT NULL;
ALTER SEQUENCE focus_sessions_server_id_seq OWNED BY focus_sessions.server_id;

ALTER TABLE focus_sessions ADD COLUMN owner_int_id bigint;
UPDATE focus_sessions SET owner_int_id = u.int_id FROM users u WHERE focus_sessions.owner_id = u.id;

-- Step 3: Focus categories — add new column
ALTER TABLE focus_categories ADD COLUMN owner_int_id bigint;
UPDATE focus_categories SET owner_int_id = u.int_id FROM users u WHERE focus_categories.owner_id = u.id;

-- Step 4: Focus session feedback — add server_id reference (before dropping old columns)
ALTER TABLE focus_session_feedback ADD COLUMN session_server_id bigint;
UPDATE focus_session_feedback fb SET session_server_id = fs.server_id
  FROM focus_sessions fs WHERE fb.owner_id = fs.owner_id AND fb.session_id = fs.id;

-- Step 5: Drop old constraints
ALTER TABLE focus_session_feedback DROP CONSTRAINT focus_session_feedback_owner_id_session_id_fkey;
ALTER TABLE focus_session_feedback DROP CONSTRAINT focus_session_feedback_pkey;
ALTER TABLE focus_sessions DROP CONSTRAINT focus_session_category;
ALTER TABLE focus_sessions DROP CONSTRAINT focus_sessions_owner_id_fkey;
ALTER TABLE focus_sessions DROP CONSTRAINT focus_sessions_pkey;
ALTER TABLE focus_categories DROP CONSTRAINT focus_categories_owner_id_fkey;
ALTER TABLE focus_categories DROP CONSTRAINT focus_categories_pkey;

-- Step 6: Rename focus_sessions.id -> client_id
ALTER TABLE focus_sessions RENAME COLUMN id TO client_id;

-- Step 7: Set NOT NULL on new columns and rebuild primary keys
ALTER TABLE focus_sessions ALTER COLUMN owner_int_id SET NOT NULL;
ALTER TABLE focus_sessions ADD PRIMARY KEY (server_id);
ALTER TABLE focus_sessions ADD CONSTRAINT focus_sessions_idempotency UNIQUE (owner_int_id, client_id);
ALTER TABLE focus_sessions ADD CONSTRAINT focus_sessions_owner_int_fkey FOREIGN KEY (owner_int_id) REFERENCES users(int_id);

ALTER TABLE focus_categories ALTER COLUMN owner_int_id SET NOT NULL;
ALTER TABLE focus_categories ADD PRIMARY KEY (owner_int_id, id);
ALTER TABLE focus_categories ADD CONSTRAINT focus_categories_owner_int_fkey FOREIGN KEY (owner_int_id) REFERENCES users(int_id);

ALTER TABLE focus_session_feedback ALTER COLUMN session_server_id SET NOT NULL;
ALTER TABLE focus_session_feedback ADD PRIMARY KEY (session_server_id);
ALTER TABLE focus_session_feedback ADD CONSTRAINT feedback_session_fk FOREIGN KEY (session_server_id) REFERENCES focus_sessions(server_id) ON DELETE CASCADE;

-- Step 8: Rebuild FK from focus_sessions to focus_categories (now using int owner)
ALTER TABLE focus_sessions ADD CONSTRAINT focus_session_category FOREIGN KEY (owner_int_id, category_id) REFERENCES focus_categories(owner_int_id, id);

-- Step 9: Rebuild indexes on new columns
DROP INDEX focus_history_page;
DROP INDEX focus_start_event;
DROP INDEX focus_end_event;
CREATE INDEX focus_history_page ON focus_sessions(owner_int_id, started_at DESC, server_id DESC);

DROP INDEX focus_category_active_name;
CREATE UNIQUE INDEX focus_category_active_name ON focus_categories(owner_int_id, lower(name)) WHERE archived_at IS NULL;

-- Step 10: Drop old columns
ALTER TABLE focus_sessions DROP COLUMN owner_id;
ALTER TABLE focus_sessions DROP COLUMN start_event_id;
ALTER TABLE focus_sessions DROP COLUMN end_event_id;
ALTER TABLE focus_sessions DROP COLUMN event_fingerprint;
ALTER TABLE focus_session_feedback DROP COLUMN owner_id;
ALTER TABLE focus_session_feedback DROP COLUMN session_id;
ALTER TABLE focus_categories DROP COLUMN owner_id;
