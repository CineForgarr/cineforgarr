-- Per-episode asset ledger: a file may cover several episodes, an episode
-- may have several historical files, and exactly one file may be active.
CREATE TABLE tv_file_episodes_v2 (
    asset_ref TEXT NOT NULL REFERENCES tv_files(asset_ref),
    episode_id INTEGER NOT NULL REFERENCES tv_episodes(episode_id),
    PRIMARY KEY(asset_ref, episode_id)
);
INSERT INTO tv_file_episodes_v2(asset_ref, episode_id) SELECT asset_ref, episode_id FROM tv_file_episodes;
DROP TABLE tv_file_episodes;
ALTER TABLE tv_file_episodes_v2 RENAME TO tv_file_episodes;
CREATE INDEX tv_file_episodes_episode ON tv_file_episodes(episode_id);

ALTER TABLE tv_files ADD COLUMN lifecycle TEXT NOT NULL DEFAULT 'materialized'
    CHECK(lifecycle IN ('materialized','imported','superseded','retired','missing','failed'));
ALTER TABLE tv_files ADD COLUMN release_title TEXT NOT NULL DEFAULT '';
ALTER TABLE tv_files ADD COLUMN advertised_resolution TEXT NOT NULL DEFAULT '';
ALTER TABLE tv_files ADD COLUMN advertised_source TEXT NOT NULL DEFAULT '';
ALTER TABLE tv_files ADD COLUMN verified_resolution TEXT NOT NULL DEFAULT '';
ALTER TABLE tv_files ADD COLUMN verified_at INTEGER;
ALTER TABLE tv_files ADD COLUMN superseded_by TEXT NOT NULL DEFAULT '';
UPDATE tv_files SET lifecycle='imported' WHERE imported_at IS NOT NULL;

CREATE TABLE tv_episode_active (
    episode_id INTEGER PRIMARY KEY REFERENCES tv_episodes(episode_id),
    asset_ref TEXT NOT NULL,
    activated_at INTEGER NOT NULL,
    FOREIGN KEY(asset_ref, episode_id) REFERENCES tv_file_episodes(asset_ref, episode_id)
);
INSERT INTO tv_episode_active(episode_id, asset_ref, activated_at)
    SELECT fe.episode_id, fe.asset_ref, f.imported_at FROM tv_file_episodes fe
    JOIN tv_files f ON f.asset_ref = fe.asset_ref WHERE f.imported_at IS NOT NULL;
CREATE INDEX tv_episode_active_asset ON tv_episode_active(asset_ref);

ALTER TABLE tv_batches ADD COLUMN purpose TEXT NOT NULL DEFAULT 'acquire' CHECK(purpose IN ('acquire','upgrade'));
ALTER TABLE tv_batches ADD COLUMN release_title TEXT NOT NULL DEFAULT '';
ALTER TABLE tv_batches ADD COLUMN advertised_resolution TEXT NOT NULL DEFAULT '';
ALTER TABLE tv_batches ADD COLUMN advertised_source TEXT NOT NULL DEFAULT '';
ALTER TABLE tv_batches ADD COLUMN closed TEXT NOT NULL DEFAULT '';

CREATE TABLE tv_episode_history (
    id INTEGER PRIMARY KEY,
    episode_id INTEGER NOT NULL REFERENCES tv_episodes(episode_id),
    at INTEGER NOT NULL,
    kind TEXT NOT NULL,
    batch INTEGER,
    asset_ref TEXT NOT NULL DEFAULT '',
    detail TEXT NOT NULL DEFAULT ''
);
CREATE INDEX tv_episode_history_episode ON tv_episode_history(episode_id, id);

CREATE TABLE tv_release_cooldowns (
    release TEXT PRIMARY KEY,
    until INTEGER NOT NULL,
    reason TEXT NOT NULL
);

-- One correlated storage incident suppresses all new acquisition claims.
CREATE TABLE storage_incidents (
    id INTEGER PRIMARY KEY,
    opened_at INTEGER NOT NULL,
    closed_at INTEGER,
    reason TEXT NOT NULL,
    affected INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX storage_incidents_open ON storage_incidents((closed_at IS NULL)) WHERE closed_at IS NULL;

ALTER TABLE tv_series ADD COLUMN profile_key TEXT REFERENCES quality_profiles(profile_key);
ALTER TABLE tv_series ADD COLUMN root_key TEXT NOT NULL DEFAULT '';
