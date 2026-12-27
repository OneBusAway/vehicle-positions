ALTER TABLE gtfs_feed_cache
    ADD COLUMN etag TEXT NOT NULL DEFAULT '',
    ADD COLUMN last_modified TEXT NOT NULL DEFAULT '';
