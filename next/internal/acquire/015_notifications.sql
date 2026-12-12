CREATE TABLE notification_reads (
    id TEXT PRIMARY KEY,
    read_at INTEGER NOT NULL
);

CREATE TABLE royal_decrees (
    period TEXT NOT NULL CHECK(period IN ('daily','weekly','monthly')),
    starts_at INTEGER NOT NULL,
    ends_at INTEGER NOT NULL CHECK(ends_at > starts_at),
    generated_at INTEGER NOT NULL,
    published_jobs INTEGER NOT NULL CHECK(published_jobs >= 0),
    indexed_jobs INTEGER NOT NULL CHECK(indexed_jobs >= 0),
    failed_jobs INTEGER NOT NULL CHECK(failed_jobs >= 0),
    storage_incidents INTEGER NOT NULL CHECK(storage_incidents >= 0),
    PRIMARY KEY(period,starts_at)
);

CREATE INDEX transitions_report_period ON transitions(at,state,job);
