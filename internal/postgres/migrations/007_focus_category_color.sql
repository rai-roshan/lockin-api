ALTER TABLE focus_categories ADD COLUMN color text NOT NULL DEFAULT 'blue'
    CHECK (color IN ('blue', 'green', 'orange', 'red', 'purple', 'teal', 'pink', 'graphite'));
