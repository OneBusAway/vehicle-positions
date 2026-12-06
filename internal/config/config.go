// Package config reads the server's settings from the environment.
package config

import (
	"fmt"
	"log/slog"
	"math"
	"os"
	"strconv"
	"time"
)

// EnvOrDefault reads a setting, falling back when it is unset or empty.
func EnvOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// EnvBoolOrDefault reads a boolean setting. An unset value, and one that does
// not parse, both fall back — a typo must not flip a flag either way — and the
// unparseable case is logged so the operator learns their setting was ignored.
func EnvBoolOrDefault(key string, fallback bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		slog.Warn("invalid boolean, using default", "key", key, "value", v, "default", fallback)
		return fallback
	}
	return b
}

// EnvDurationOrDefault reads a duration setting. An unset value falls back, and
// so does one that does not parse, which is logged.
func EnvDurationOrDefault(key string, fallback time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			slog.Warn("invalid duration, using default", "key", key, "value", v, "default", fallback)
			return fallback
		}
		return d
	}
	return fallback
}

// EnvInt32OrDefault reads a positive 32-bit integer from the environment. The
// 32-bit bound is deliberate: these values reach the database as int32 query
// parameters, and parsing wider would let an oversized value wrap to a negative.
func EnvInt32OrDefault(key string, fallback int32) int32 {
	if v := os.Getenv(key); v != "" {
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil || n < 1 {
			slog.Warn("invalid positive integer, using default", "key", key, "value", v, "default", fallback)
			return fallback
		}
		return int32(n)
	}
	return fallback
}

// EnvBool reads a boolean from the environment, returning fallback when the
// variable is unset. Unlike the EnvOrDefault helpers above it reports a bad
// value instead of warning and defaulting, so a caller gating a security
// control can refuse to start rather than guess which way the operator meant.
func EnvBool(key string, fallback bool) (bool, error) {
	v := os.Getenv(key)
	if v == "" {
		return fallback, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s must be true or false, got %q", key, v)
	}
	return b, nil
}

// EnvNonNegativeDurationOrDefault reads a duration that may be zero but not
// negative: a zero on-time margin is a strict agency's choice, while a
// negative one would call a vehicle on time only when it is off schedule.
func EnvNonNegativeDurationOrDefault(key string, fallback time.Duration) time.Duration {
	d := EnvDurationOrDefault(key, fallback)
	if d < 0 {
		slog.Warn("duration must not be negative, using default", "key", key, "value", d, "default", fallback)
		return fallback
	}
	return d
}

// EnvFloatOrDefault reads a float setting, falling back to the default when it
// is absent or unparseable.
func EnvFloatOrDefault(key string, fallback float64) float64 {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	f, err := strconv.ParseFloat(v, 64)
	// NaN and ±Inf parse, but a threshold compared against either is never
	// exceeded, which silently disables the check it configures.
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		slog.Warn("invalid float, using default", "key", key, "value", v, "default", fallback)
		return fallback
	}
	return f
}

// EnvPositiveDurationOrDefault reads a duration setting that must be positive.
// A value an operator can configure but nothing below can survive — a ticker
// interval, a freshness or staleness window, a token lifetime, a retention
// window — falls back to the default rather than disabling the thing it
// measures.
func EnvPositiveDurationOrDefault(key string, fallback time.Duration) time.Duration {
	d := EnvDurationOrDefault(key, fallback)
	if d <= 0 {
		slog.Warn("rider: duration must be positive, using default", "key", key, "value", d, "default", fallback)
		return fallback
	}
	return d
}

// EnvPositiveFloatOrDefault is EnvPositiveDurationOrDefault for the thresholds
// measured in metres and metres per second: zero metres rejects every point as
// off-route, and zero m/s makes every movement implausible.
func EnvPositiveFloatOrDefault(key string, fallback float64) float64 {
	v := EnvFloatOrDefault(key, fallback)
	if v <= 0 {
		slog.Warn("rider: value must be positive, using default", "key", key, "value", v, "default", fallback)
		return fallback
	}
	return v
}
