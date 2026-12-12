CREATE TABLE quality_profiles (
    profile_key TEXT PRIMARY KEY,
    definition TEXT NOT NULL CHECK(length(definition) <= 8192)
);
