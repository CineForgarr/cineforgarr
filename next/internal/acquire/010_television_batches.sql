CREATE TABLE tv_availability (
    episode_id INTEGER PRIMARY KEY REFERENCES tv_episodes(episode_id),
    state TEXT NOT NULL CHECK(state IN ('unobserved','verified_absent','available','storage_unavailable')),
    observed_at INTEGER NOT NULL
);
CREATE TABLE tv_batches (
    id INTEGER PRIMARY KEY,
    series INTEGER NOT NULL,
    season INTEGER NOT NULL,
    created_at INTEGER NOT NULL,
    FOREIGN KEY(series,season) REFERENCES tv_seasons(series,season)
);
CREATE TABLE tv_batch_members (
    batch INTEGER NOT NULL REFERENCES tv_batches(id),
    episode_id INTEGER NOT NULL REFERENCES tv_episodes(episode_id),
    state TEXT NOT NULL CHECK(state IN ('reserved','materialized','imported','missing_from_manifest','failed_release')),
    PRIMARY KEY(batch,episode_id)
);
CREATE TABLE tv_episode_claims (
    episode_id INTEGER PRIMARY KEY,
    batch INTEGER NOT NULL,
    FOREIGN KEY(batch,episode_id) REFERENCES tv_batch_members(batch,episode_id)
);
CREATE TABLE tv_files (
    asset_ref TEXT PRIMARY KEY,
    storage_id TEXT NOT NULL UNIQUE,
    batch INTEGER NOT NULL REFERENCES tv_batches(id),
    imported_at INTEGER
);
CREATE TABLE tv_file_episodes (
    episode_id INTEGER PRIMARY KEY REFERENCES tv_episodes(episode_id),
    asset_ref TEXT NOT NULL REFERENCES tv_files(asset_ref)
);
CREATE INDEX tv_file_episodes_asset ON tv_file_episodes(asset_ref);
