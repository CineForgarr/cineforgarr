CREATE TABLE indexer_configs (
    indexer_key TEXT PRIMARY KEY,
    label TEXT NOT NULL,
    endpoint TEXT NOT NULL,
    credential_slot TEXT NOT NULL,
    daily_limit INTEGER NOT NULL CHECK(daily_limit BETWEEN 1 AND 10000),
    min_interval_ms INTEGER NOT NULL CHECK(min_interval_ms BETWEEN 0 AND 60000),
    enabled INTEGER NOT NULL CHECK(enabled IN (0,1))
);
