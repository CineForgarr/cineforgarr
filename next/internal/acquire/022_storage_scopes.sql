-- A legacy unscoped incident remains a global hold. New observations have
-- independent witnesses per root and media type.
ALTER TABLE storage_incidents ADD COLUMN root_key TEXT NOT NULL DEFAULT '';
ALTER TABLE storage_incidents ADD COLUMN media TEXT NOT NULL DEFAULT '';
DROP INDEX storage_incidents_open;
CREATE UNIQUE INDEX storage_incidents_open ON storage_incidents(root_key,media) WHERE closed_at IS NULL;

CREATE INDEX movie_records_root ON movie_records(root_key,tmdb_id);
CREATE INDEX tv_series_root ON tv_series(root_key,tmdb_id);

-- Placement is immutable once assigned (including after catalog removal).
CREATE TRIGGER movie_root_bound BEFORE UPDATE OF root_key ON movie_records
WHEN OLD.root_key<>'' AND NEW.root_key<>OLD.root_key
BEGIN SELECT RAISE(ABORT, 'destination_bound'); END;

CREATE TRIGGER tv_root_bound BEFORE UPDATE OF root_key ON tv_series
WHEN OLD.root_key<>'' AND NEW.root_key<>OLD.root_key
BEGIN SELECT RAISE(ABORT, 'destination_bound'); END;
