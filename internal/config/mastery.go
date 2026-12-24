package config

// DefaultMaxMasteredTopics is the default maximum unique mastered topics per request.
const DefaultMaxMasteredTopics = 500

// Mastery limits the learner history accepted by the service.
type Mastery struct {
	MaxTopics int
}

// MaxStudyOrderTargets is the most target topics of a study order and the most
// failed topics of a topic check: the larger of MAX_FAILED_TOPICS and
// MAX_MASTERED_TOPICS. Neither calls a model, so they can take more topics than a
// plan, and never fewer.
func (c Config) MaxStudyOrderTargets() int {
	return max(c.MaxFailedTopics, c.Mastery.MaxTopics)
}

func loadMastery(getenv func(string) string, c *Config) error {
	c.Mastery.MaxTopics = DefaultMaxMasteredTopics
	return setPositiveInt(getenv, "MAX_MASTERED_TOPICS", &c.Mastery.MaxTopics)
}
