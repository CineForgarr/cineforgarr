-- Movie acquisition generations: the first job keeps key tmdb:<id>; later
-- re-requests and upgrades use tmdb:<id>~<n>, preserving jobs.movie UNIQUE.
CREATE TABLE movie_generations (
    job INTEGER PRIMARY KEY REFERENCES jobs(id),
    tmdb_id INTEGER NOT NULL,
    generation INTEGER NOT NULL CHECK(generation >= 1),
    purpose TEXT NOT NULL CHECK(purpose IN ('initial','rerequest','upgrade')),
    replaces_asset TEXT NOT NULL DEFAULT '',
    advertised_resolution TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    UNIQUE(tmdb_id, generation)
);
INSERT INTO movie_generations(job,tmdb_id,generation,purpose,created_at)
    SELECT id, CAST(substr(movie,6) AS INTEGER), 1, 'initial', due FROM jobs WHERE catalog_managed=1;

ALTER TABLE movie_assets ADD COLUMN lifecycle TEXT NOT NULL DEFAULT 'materialized'
    CHECK(lifecycle IN ('materialized','imported','superseded','retired','missing','failed'));
ALTER TABLE movie_assets ADD COLUMN advertised_resolution TEXT NOT NULL DEFAULT '';
ALTER TABLE movie_assets ADD COLUMN verified_resolution TEXT NOT NULL DEFAULT '';
ALTER TABLE movie_assets ADD COLUMN availability TEXT NOT NULL DEFAULT 'unobserved'
    CHECK(availability IN ('unobserved','available','missing','storage_unavailable'));
ALTER TABLE movie_assets ADD COLUMN availability_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE movie_assets ADD COLUMN superseded_by TEXT NOT NULL DEFAULT '';
UPDATE movie_assets SET lifecycle='imported' WHERE imported_at IS NOT NULL;

CREATE TABLE movie_active (
    tmdb_id INTEGER PRIMARY KEY REFERENCES movie_records(tmdb_id),
    asset_reference TEXT NOT NULL UNIQUE REFERENCES movie_assets(asset_reference),
    activated_at INTEGER NOT NULL
);
INSERT INTO movie_active(tmdb_id,asset_reference,activated_at)
    SELECT a.tmdb_id, a.asset_reference, a.imported_at FROM movie_assets a
    WHERE a.imported_at IS NOT NULL AND a.asset_reference = (
        SELECT b.asset_reference FROM movie_assets b WHERE b.tmdb_id=a.tmdb_id AND b.imported_at IS NOT NULL
        ORDER BY b.imported_at DESC, b.asset_reference LIMIT 1);

CREATE TABLE movie_history (
    id INTEGER PRIMARY KEY,
    tmdb_id INTEGER NOT NULL,
    at INTEGER NOT NULL,
    kind TEXT NOT NULL,
    job INTEGER,
    asset_reference TEXT NOT NULL DEFAULT '',
    detail TEXT NOT NULL DEFAULT ''
);
CREATE INDEX movie_history_movie ON movie_history(tmdb_id, id);

-- Release cooldowns apply to movies and television alike.
ALTER TABLE tv_release_cooldowns RENAME TO release_cooldowns;
