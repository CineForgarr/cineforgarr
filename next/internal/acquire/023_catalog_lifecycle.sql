CREATE TABLE catalog_policy (
    id INTEGER PRIMARY KEY CHECK(id=1),
    movie_delay_days INTEGER NOT NULL CHECK(movie_delay_days BETWEEN 0 AND 90)
);
INSERT INTO catalog_policy VALUES (1,0);

CREATE TABLE catalog_refresh (
    media TEXT NOT NULL CHECK(media IN ('movie','series')),
    tmdb_id INTEGER NOT NULL,
    attempted_at INTEGER NOT NULL,
    next_at INTEGER NOT NULL,
    failures INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL,
    PRIMARY KEY(media,tmdb_id)
);
