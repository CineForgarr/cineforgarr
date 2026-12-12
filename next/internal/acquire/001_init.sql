CREATE TABLE jobs (
    id INTEGER PRIMARY KEY,
    movie TEXT NOT NULL UNIQUE,
    state TEXT NOT NULL,
    submission_key TEXT UNIQUE,
    release TEXT NOT NULL DEFAULT '',
    receipt TEXT UNIQUE,
    asset TEXT NOT NULL DEFAULT '',
    failure TEXT NOT NULL DEFAULT '',
    checks INTEGER NOT NULL DEFAULT 0,
    due INTEGER NOT NULL
);
CREATE INDEX jobs_due ON jobs(due, id);
CREATE TABLE transitions (
    seq INTEGER PRIMARY KEY,
    job INTEGER NOT NULL REFERENCES jobs(id),
    state TEXT NOT NULL,
    reason TEXT NOT NULL,
    at INTEGER NOT NULL
);
CREATE INDEX transitions_job ON transitions(job, seq);
CREATE TABLE reservations (
    job INTEGER PRIMARY KEY REFERENCES jobs(id),
    submission_key TEXT NOT NULL UNIQUE,
    day TEXT NOT NULL
);
CREATE INDEX reservations_day ON reservations(day);
CREATE TABLE controls (
    id INTEGER PRIMARY KEY CHECK(id = 1),
    paused INTEGER NOT NULL CHECK(paused IN (0, 1))
);
INSERT INTO controls VALUES (1, 0);
