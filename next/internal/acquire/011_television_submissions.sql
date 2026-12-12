CREATE TABLE tv_submissions (
    batch INTEGER PRIMARY KEY REFERENCES tv_batches(id),
    submission_key TEXT NOT NULL UNIQUE,
    day TEXT NOT NULL,
    release TEXT NOT NULL,
    state TEXT NOT NULL CHECK(state IN ('submitting','submission_uncertain','accepted','failed','requires_intervention')),
    receipt TEXT UNIQUE,
    failure TEXT NOT NULL DEFAULT '',
    checks INTEGER NOT NULL DEFAULT 0,
    due INTEGER NOT NULL
);
CREATE INDEX tv_submissions_day ON tv_submissions(day);
