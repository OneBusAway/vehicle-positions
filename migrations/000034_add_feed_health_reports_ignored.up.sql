-- A live report whose fix is coarser than 100 m is answered and dropped. It
-- is counted apart from the accepted reports, so an hour keeps that count too.
-- Hours saved before this had no such reports.
ALTER TABLE feed_health_hours ADD COLUMN reports_ignored BIGINT NOT NULL DEFAULT 0;
