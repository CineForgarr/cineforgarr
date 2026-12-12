-- Optional per-indexer quotas; 0 means no limit beyond the daily request
-- limit. Grabs are NZB downloads (t=get).
ALTER TABLE indexer_configs ADD COLUMN hourly_limit INTEGER NOT NULL DEFAULT 0 CHECK(hourly_limit BETWEEN 0 AND 10000);
ALTER TABLE indexer_configs ADD COLUMN daily_grab_limit INTEGER NOT NULL DEFAULT 0 CHECK(daily_grab_limit BETWEEN 0 AND 10000);
CREATE INDEX indexer_requests_recent ON indexer_requests(indexer_key, reserved_at);
