CREATE TABLE acquisition_attempts (
    submission_key TEXT PRIMARY KEY,
    job INTEGER NOT NULL REFERENCES jobs(id),
    day TEXT NOT NULL,
    release TEXT NOT NULL,
    receipt TEXT UNIQUE,
    definitive_failure INTEGER NOT NULL DEFAULT 0 CHECK(definitive_failure IN (0, 1)),
    UNIQUE(job, release)
);
CREATE INDEX acquisition_attempts_day ON acquisition_attempts(day);
CREATE INDEX acquisition_attempts_job ON acquisition_attempts(job);

INSERT INTO acquisition_attempts(submission_key, job, day, release, receipt, definitive_failure)
SELECT r.submission_key, r.job, r.day, j.release, j.receipt,
       CASE WHEN j.state='failed' AND j.failure='individual_release' THEN 1 ELSE 0 END
FROM reservations r JOIN jobs j ON j.id=r.job;
