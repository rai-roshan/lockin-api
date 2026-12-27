-- Categories get an auto-increment number id from the database, in place of the UUID the app sent.

-- Step 1: number every category
ALTER TABLE focus_categories ADD COLUMN server_id bigint GENERATED ALWAYS AS IDENTITY;

-- Step 2: point sessions at the number, and stop if any session would lose its category
ALTER TABLE focus_sessions ADD COLUMN category_server_id bigint;
UPDATE focus_sessions s SET category_server_id = c.server_id
  FROM focus_categories c WHERE c.owner_int_id = s.owner_int_id AND c.id = s.category_id;
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM focus_sessions WHERE category_id IS NOT NULL AND category_server_id IS NULL) THEN
        RAISE EXCEPTION 'a focus session would lose its category';
    END IF;
END $$;

-- Step 3: swap the keys and drop the UUIDs. The session link includes the owner, so a session can't
-- point to another user's category.
ALTER TABLE focus_sessions DROP CONSTRAINT focus_session_category;
ALTER TABLE focus_categories DROP CONSTRAINT focus_categories_pkey;
ALTER TABLE focus_categories ADD PRIMARY KEY (server_id);
ALTER TABLE focus_categories ADD CONSTRAINT focus_category_owner UNIQUE (owner_int_id, server_id);
ALTER TABLE focus_sessions ADD CONSTRAINT focus_session_category
    FOREIGN KEY (owner_int_id, category_server_id) REFERENCES focus_categories(owner_int_id, server_id);
ALTER TABLE focus_sessions DROP COLUMN category_id;
ALTER TABLE focus_categories DROP COLUMN id;
