ALTER TABLE indexer_configs ADD COLUMN priority INTEGER NOT NULL DEFAULT 25 CHECK(priority BETWEEN 1 AND 100);
ALTER TABLE indexer_configs ADD COLUMN movie_search INTEGER NOT NULL DEFAULT 1 CHECK(movie_search IN (0,1));
ALTER TABLE indexer_configs ADD COLUMN tv_search INTEGER NOT NULL DEFAULT 1 CHECK(tv_search IN (0,1));
ALTER TABLE indexer_configs ADD COLUMN categories TEXT NOT NULL DEFAULT '[]' CHECK(length(categories) <= 1024);
ALTER TABLE indexer_configs ADD COLUMN rate_limit_cooldown_s INTEGER NOT NULL DEFAULT 900 CHECK(rate_limit_cooldown_s BETWEEN 0 AND 86400);
ALTER TABLE indexer_configs ADD COLUMN auth_cooldown_s INTEGER NOT NULL DEFAULT 3600 CHECK(auth_cooldown_s BETWEEN 0 AND 86400);
ALTER TABLE indexer_requests ADD COLUMN result_count INTEGER;
CREATE TABLE indexer_capabilities (
    indexer_key TEXT PRIMARY KEY,
    probed_at INTEGER NOT NULL,
    definition TEXT NOT NULL CHECK(length(definition) <= 16384)
);
