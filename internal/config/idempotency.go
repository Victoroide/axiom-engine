package config

import "time"

// Idempotency configures retention of successful plan responses.
type Idempotency struct {
	TTL        time.Duration
	MaxEntries int
}

func loadIdempotency(getenv func(string) string, c *Config) error {
	c.Idempotency = Idempotency{TTL: 24 * time.Hour, MaxEntries: 10000}
	if err := setDuration(getenv, "IDEMPOTENCY_TTL", &c.Idempotency.TTL, true); err != nil {
		return err
	}
	return setPositiveInt(getenv, "IDEMPOTENCY_MAX_ENTRIES", &c.Idempotency.MaxEntries)
}
