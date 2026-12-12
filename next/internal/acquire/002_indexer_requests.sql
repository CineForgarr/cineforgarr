CREATE TABLE indexer_requests (
    id INTEGER PRIMARY KEY,
    indexer_key TEXT NOT NULL,
    mode TEXT NOT NULL CHECK(mode IN ('caps', 'movie', 'tvsearch')),
    utc_day TEXT NOT NULL,
    reserved_at INTEGER NOT NULL,
    completed_at INTEGER,
    outcome TEXT NOT NULL DEFAULT 'pending'
);
CREATE INDEX indexer_requests_usage ON indexer_requests(indexer_key, utc_day);
CREATE INDEX indexer_requests_history ON indexer_requests(indexer_key, id DESC);
CREATE TABLE indexer_cooldowns (
    indexer_key TEXT PRIMARY KEY,
    until_ms INTEGER NOT NULL
);
