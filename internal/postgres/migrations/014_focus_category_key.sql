-- Identifies duplicate names. The API computes it (categoryKey in categories.go); rows from before
-- this migration stay NULL until `lockin-api backfill-category-keys` runs.
ALTER TABLE focus_categories ADD COLUMN key_word text;
CREATE UNIQUE INDEX focus_category_key ON focus_categories(owner_int_id, key_word);
