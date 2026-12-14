-- Learn residual variance from observations collected after this migration.
--
-- Existing segment_times rows have no retained variance history. NULL means
-- unknown variance; it must not be interpreted as zero variance.
--
-- The columns are nullable and have no defaults, avoiding a table rewrite
-- or historical backfill. The constraint is added NOT VALID so PostgreSQL
-- does not scan all existing rows during the migration. It is enforced for
-- subsequent inserts and updates.

ALTER TABLE segment_times
    ADD COLUMN variance_runs INTEGER,
    ADD COLUMN residual_mean_s DOUBLE PRECISION,
    ADD COLUMN residual_variance_s2 DOUBLE PRECISION,
    ADD CONSTRAINT segment_times_variance_state_check
        CHECK (
            (
                variance_runs IS NULL
                AND residual_mean_s IS NULL
                AND residual_variance_s2 IS NULL
            )
            OR
            (
                variance_runs IS NOT NULL
                AND variance_runs > 0
                AND residual_mean_s IS NOT NULL
                AND residual_variance_s2 IS NOT NULL
                AND residual_variance_s2 >= 0
            )
        ) NOT VALID;
