CREATE TABLE tv_series (
    tmdb_id INTEGER PRIMARY KEY,
    tvdb_id INTEGER UNIQUE,
    title TEXT NOT NULL,
    status TEXT NOT NULL CHECK(status IN ('continuing','ended','unknown')),
    refreshed_at INTEGER NOT NULL,
    monitor TEXT NOT NULL DEFAULT '{"mode":"none","include_specials":false}'
);
CREATE TABLE tv_seasons (
    series INTEGER NOT NULL REFERENCES tv_series(tmdb_id),
    season INTEGER NOT NULL,
    PRIMARY KEY(series,season)
);
CREATE TABLE tv_episodes (
    episode_id INTEGER PRIMARY KEY,
    series INTEGER NOT NULL,
    season INTEGER NOT NULL,
    episode INTEGER NOT NULL,
    title TEXT NOT NULL,
    air_date TEXT NOT NULL,
    UNIQUE(series,season,episode),
    FOREIGN KEY(series,season) REFERENCES tv_seasons(series,season)
);
CREATE TABLE tv_episode_keys (
    series INTEGER NOT NULL REFERENCES tv_series(tmdb_id),
    scheme TEXT NOT NULL,
    season INTEGER NOT NULL,
    episode INTEGER NOT NULL,
    episode_id INTEGER NOT NULL REFERENCES tv_episodes(episode_id),
    PRIMARY KEY(series,scheme,season,episode)
);
CREATE INDEX tv_episode_keys_by_episode ON tv_episode_keys(episode_id);
