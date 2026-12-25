-- What was searched for in the databases that ask to keep it (config search_log), per UTC day:
-- how many times, and how many of those found nothing. Never who searched. Kept for a limited
-- time and a limited number of different searches per database and day (AddSearches caps them).
CREATE TABLE search_log (
    org_id         TEXT   NOT NULL,
    database_id    TEXT   NOT NULL,
    day            TEXT   NOT NULL,
    words          TEXT   NOT NULL,
    searches       BIGINT NOT NULL DEFAULT 0,
    empty_searches BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (database_id, day, words)
);
