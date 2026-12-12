ALTER TABLE jobs ADD COLUMN catalog_manual INTEGER NOT NULL DEFAULT 0 CHECK(catalog_manual IN (0,1));
