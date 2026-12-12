-- A definitively failed release closes its operator batch as 'failed' (the
-- release is cooled down and the episodes freed) instead of parking the
-- season in 'intervention'. Rebuild to widen the state CHECK; rows are kept.
CREATE TABLE operator_tv_work_v19 (
    batch INTEGER PRIMARY KEY REFERENCES tv_batches(id),
    release_ref TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','indexed','intervention','failed')),
    due INTEGER NOT NULL,
    retries INTEGER NOT NULL DEFAULT 0
);
INSERT INTO operator_tv_work_v19(batch,release_ref,state,due,retries)
    SELECT batch,release_ref,state,due,retries FROM operator_tv_work;
DROP TABLE operator_tv_work;
ALTER TABLE operator_tv_work_v19 RENAME TO operator_tv_work;
CREATE INDEX operator_tv_pending ON operator_tv_work(due,batch) WHERE state='pending';
