package config

// DefaultMaxMasteredTopics is the default maximum unique mastered topics per request.
const DefaultMaxMasteredTopics = 500

// Mastery limits the learner history accepted by the service.
type Mastery struct {
	MaxTopics int
}

func loadMastery(getenv func(string) string, c *Config) error {
	c.Mastery.MaxTopics = DefaultMaxMasteredTopics
	return setPositiveInt(getenv, "MAX_MASTERED_TOPICS", &c.Mastery.MaxTopics)
}
