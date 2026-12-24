package domain

// Topic describes a concept and its direct prerequisite relationships.
type Topic struct {
	Name          string   `json:"name" validate:"required" example:"Recursion"`
	Prerequisites []string `json:"prerequisites" validate:"required" example:"Functions"`
	Dependents    []string `json:"dependents" validate:"required" example:"Dynamic Programming,Merge Sort"`
}

// StudyTopic is a topic to study, with the explanation and the links that the
// operator approved for it.
type StudyTopic struct {
	Name          string   `json:"name" validate:"required" example:"Recursion"`
	Prerequisites []string `json:"prerequisites" validate:"required" example:"Functions"`
	Dependents    []string `json:"dependents" validate:"required" example:"Dynamic Programming,Merge Sort"`

	// Explanation is the text that the operator approved for the topic, as plain
	// text. It is absent for a topic without one.
	Explanation string `maxLength:"1000" json:"explanation,omitempty" jsonschema:"Text about the topic that the operator approved; absent if there is none" example:"Recursion solves a problem with a smaller copy of the same problem."`

	// Resources holds at most three approved links of the topic, chosen as in a
	// plan. Without a vark_profile in the request they are the first ones. It is
	// absent for a topic without approved links.
	Resources []Resource `json:"resources,omitempty" validate:"max=3"`
}

// TopicsResponse contains concepts sorted by their stored names.
type TopicsResponse struct {
	Topics []Topic `json:"topics" validate:"required"`
}

// TopicPathResponse contains a concept's prerequisites in study order.
// PrerequisiteChain excludes Topic; Dependents contains only direct dependents.
type TopicPathResponse struct {
	Topic             string   `json:"topic" validate:"required" example:"Recursion"`
	PrerequisiteChain []string `json:"prerequisite_chain" validate:"required" example:"Functions"`
	Dependents        []string `json:"dependents" validate:"required" example:"Dynamic Programming,Merge Sort"`
}

// NextTopicsRequest selects the learner's mastered topics, optional goals and
// the number of topics to return. The server stores none of it.
type NextTopicsRequest struct {
	// MasteredTopics lists what the learner knows. Mastering a topic does not
	// imply mastery of its prerequisites.
	MasteredTopics []string `json:"mastered_topics,omitempty" example:"Variables,Objects,Classes"`

	// TargetTopics limits the search to these goals and their prerequisites.
	// Empty means the whole curriculum.
	TargetTopics []string `json:"target_topics,omitempty" example:"Design Patterns"`

	// Limit is the number of topics to return, from 1 to 100. The default is 20.
	Limit *int `json:"limit,omitempty" minimum:"1" maximum:"100" default:"20" example:"20"`

	// VARKProfile selects the approved links that fit a learning style. It has no
	// effect on the topics.
	VARKProfile *string `json:"vark_profile,omitempty" example:"visual" enums:"visual,auditory,read_write,kinesthetic"`
}

// NextTopicsResponse lists topics that are not mastered and whose direct
// prerequisites all are. Total counts every match before the limit applies.
type NextTopicsResponse struct {
	Topics []StudyTopic `json:"topics" validate:"required"`
	Total  int          `json:"total" validate:"required" example:"2"`
}

// StudyOrderRequest selects the topics to reach and what the learner has
// mastered. The server stores none of it.
type StudyOrderRequest struct {
	// TargetTopics lists the topics to reach, for example the failed ones. At
	// least one is required, and at most the larger of MAX_FAILED_TOPICS and
	// MAX_MASTERED_TOPICS are allowed.
	TargetTopics []string `json:"target_topics" validate:"required,min=1" example:"Design Patterns"`

	// MasteredTopics lists what the learner knows. Mastering a topic does not
	// imply mastery of its prerequisites.
	MasteredTopics []string `json:"mastered_topics,omitempty" example:"Variables,Objects,Classes"`

	// VARKProfile selects the approved links that fit a learning style. It has no
	// effect on the topics and their order.
	VARKProfile *string `json:"vark_profile,omitempty" example:"visual" enums:"visual,auditory,read_write,kinesthetic"`
}

// StudyOrderResponse lists every topic that is still to learn, each after its
// prerequisites.
type StudyOrderResponse struct {
	Topics []StudyTopic `json:"topics" validate:"required"`
}
