-- NZB downloads (t=get) are charged to the same per-indexer daily ledger as
-- searches. SQLite cannot alter a CHECK constraint, so the table is rebuilt.
CREATE TABLE indexer_requests_v17 (
    id INTEGER PRIMARY KEY,
    indexer_key TEXT NOT NULL,
    mode TEXT NOT NULL CHECK(mode IN ('caps', 'movie', 'tvsearch', 'get')),
    utc_day TEXT NOT NULL,
    reserved_at INTEGER NOT NULL,
    completed_at INTEGER,
    outcome TEXT NOT NULL DEFAULT 'pending',
    result_count INTEGER
);
INSERT INTO indexer_requests_v17(id,indexer_key,mode,utc_day,reserved_at,completed_at,outcome,result_count)
    SELECT id,indexer_key,mode,utc_day,reserved_at,completed_at,outcome,result_count FROM indexer_requests;
DROP TABLE indexer_requests;
ALTER TABLE indexer_requests_v17 RENAME TO indexer_requests;
CREATE INDEX indexer_requests_usage ON indexer_requests(indexer_key, utc_day);
CREATE INDEX indexer_requests_history ON indexer_requests(indexer_key, id DESC);
