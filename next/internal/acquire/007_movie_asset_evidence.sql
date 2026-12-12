CREATE TABLE movie_assets (
    asset_reference TEXT PRIMARY KEY,
    tmdb_id INTEGER NOT NULL REFERENCES movie_records(tmdb_id),
    job INTEGER REFERENCES jobs(id),
    origin TEXT NOT NULL DEFAULT 'acquisition' CHECK(origin IN ('acquisition','adoption')),
    materialized_at INTEGER NOT NULL,
    imported_at INTEGER,
    indexed_at INTEGER,
    accessible_at INTEGER,
    playback_verified_at INTEGER
);
CREATE INDEX movie_assets_movie ON movie_assets(tmdb_id,materialized_at);
