CREATE TABLE operator_tv_work (
    batch INTEGER PRIMARY KEY REFERENCES tv_batches(id),
    release_ref TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','indexed','intervention')),
    due INTEGER NOT NULL,
    retries INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX operator_tv_pending ON operator_tv_work(due,batch) WHERE state='pending';
