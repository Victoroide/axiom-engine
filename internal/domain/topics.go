package domain

// Topic describes a concept and its direct prerequisite relationships.
type Topic struct {
	Name          string   `json:"name" validate:"required" example:"Recursion"`
	Prerequisites []string `json:"prerequisites" validate:"required" example:"Functions"`
	Dependents    []string `json:"dependents" validate:"required" example:"Dynamic Programming,Merge Sort"`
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
