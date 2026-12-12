-- Post-import evidence for television files, matching the movie lifecycle
-- (indexed -> accessible -> sampled_playable). Indexing alone never implies
-- playback: a row exists only after a bounded read through the library link
-- or measured, decoded playback progress the media server reported for the
-- exact file.
CREATE TABLE tv_file_evidence (
    asset_ref TEXT NOT NULL REFERENCES tv_files(asset_ref),
    kind TEXT NOT NULL CHECK(kind IN ('verified_asset_read','decoded_time_progress')),
    bytes INTEGER NOT NULL DEFAULT 0,
    decoded_ms INTEGER NOT NULL DEFAULT 0,
    observed_at INTEGER NOT NULL,
    PRIMARY KEY(asset_ref, kind)
);
