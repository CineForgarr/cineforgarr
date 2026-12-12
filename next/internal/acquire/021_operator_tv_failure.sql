-- Sanitized reason for the last failed operator TV step ("stage:class"),
-- so an intervention is explainable. No paths, URLs or credentials.
ALTER TABLE operator_tv_work ADD COLUMN failure TEXT NOT NULL DEFAULT '';
