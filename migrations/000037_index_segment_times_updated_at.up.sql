-- What changed in segment_times after a time, which the server reads after
-- each learning pass (ListSegmentTimesSince) instead of the whole table. At a
-- million rows, a very large agency's, the read takes under a millisecond with
-- this index and 130 ms of reading the whole table without it.
--
-- Not CONCURRENTLY, as in 000036: migrations run at startup, before the
-- server listens, so nothing writes to segment_times while the index builds.
CREATE INDEX idx_segment_times_updated_at ON segment_times (updated_at);
