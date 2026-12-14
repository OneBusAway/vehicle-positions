ALTER TABLE segment_times
    DROP CONSTRAINT IF EXISTS segment_times_variance_state_check,
    DROP COLUMN IF EXISTS variance_runs,
    DROP COLUMN IF EXISTS residual_mean_s,
    DROP COLUMN IF EXISTS residual_variance_s2;
