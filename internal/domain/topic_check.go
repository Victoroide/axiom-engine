package domain

// TopicCheckRequest selects the topics a learner failed and the ones the learner
// has mastered. Together the two lists hold everything that is known so far. The
// server stores none of it.
type TopicCheckRequest struct {
	// FailedTopics lists the topics the learner failed, and every checked topic
	// that the learner failed. At least one is required, and at most the larger of
	// MAX_FAILED_TOPICS and MAX_MASTERED_TOPICS are allowed.
	FailedTopics []string `json:"failed_topics" validate:"required,min=1" example:"Design Patterns"`

	// MasteredTopics lists the topics the learner knows, and every checked topic
	// that the learner passed. Here a mastered topic counts as proof that the
	// learner knows its prerequisites too, unless one of them, at any depth, is in
	// failed_topics.
	MasteredTopics []string `json:"mastered_topics,omitempty" example:"Classes"`
}

// TopicCheckResponse names the topic to check next, or the topic to start with
// once the gap is found. Exactly one of Check and StartWith is set.
type TopicCheckResponse struct {
	// Check is the topic to test the learner on next. It is null once the gap is found.
	Check *Topic `json:"check" validate:"required" extensions:"x-nullable"`

	// StartWith is a failed topic whose prerequisites all count as known. It is
	// null while there is a topic to check.
	StartWith *Topic `json:"start_with" validate:"required" extensions:"x-nullable"`

	// OpenCount is the number of topics that can still be the gap below the failed
	// topic in question. It is 0 once the gap is found.
	OpenCount int `json:"open_count" validate:"required" example:"3"`

	// KnownTopics lists the prerequisites of the failed topics that count as
	// known, sorted by name.
	KnownTopics []string `json:"known_topics" validate:"required" example:"Classes,Objects,Variables"`
}
