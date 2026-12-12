CREATE TABLE indexer_usage (
    indexer TEXT PRIMARY KEY REFERENCES indexer_configs(indexer_key) ON DELETE CASCADE,
    automatic INTEGER NOT NULL CHECK(automatic IN(0,1)),
    interactive INTEGER NOT NULL CHECK(interactive IN(0,1)),
    feed INTEGER NOT NULL CHECK(feed IN(0,1))
);
CREATE TABLE subtitle_profiles (
    scope TEXT PRIMARY KEY,
    definition TEXT NOT NULL
);
