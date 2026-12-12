CREATE TABLE movie_metadata (
    tmdb_id INTEGER PRIMARY KEY,
    imdb_id TEXT UNIQUE,
    definition TEXT NOT NULL CHECK(length(definition) <= 8192),
    refreshed_at INTEGER NOT NULL
);
CREATE TABLE movie_records (
    tmdb_id INTEGER PRIMARY KEY REFERENCES movie_metadata(tmdb_id),
    monitored INTEGER NOT NULL CHECK(monitored IN (0,1)),
    profile_key TEXT NOT NULL REFERENCES quality_profiles(profile_key),
    root_key TEXT NOT NULL,
    removed_at INTEGER
);
ALTER TABLE jobs ADD COLUMN catalog_managed INTEGER NOT NULL DEFAULT 0 CHECK(catalog_managed IN (0,1));
