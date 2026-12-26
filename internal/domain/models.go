// Package domain defines the request, response and graph types.
package domain

// AdaptivePlanRequest is the inbound HTTP request body accepted by the
// POST /api/v1/adaptive-plan endpoint. It encapsulates the student context
// required by the multi-stage reasoning pipeline to produce a personalized
// study plan.
//
// Required field: FailedTopics (at least one element).
// StudentID and CourseID stay within the service and are returned verbatim
// in the response envelope.
type AdaptivePlanRequest struct {
	// StudentID is the platform-level identifier for the learner.
	StudentID string `json:"student_id" example:"student-42"`

	// CourseID identifies the course within which the adaptive plan is scoped.
	CourseID string `json:"course_id" example:"cs101"`

	// FailedTopics is a non-empty list of knowledge-graph node names
	// representing concepts the student has not yet mastered.
	FailedTopics []string `json:"failed_topics" validate:"required,min=1" example:"Polymorphism,Recursion"`

	// MasteredTopics lists concepts already known by the learner.
	MasteredTopics []string `json:"mastered_topics,omitempty" example:"Functions"`

	// VARKProfile chooses the form of the links, not the topics, their order or the
	// explanation. Without it, links of every form are allowed. It is a preference,
	// not a measured trait of the learner. An empty string is refused.
	VARKProfile string `json:"vark_profile" example:"visual" enums:"visual,auditory,read_write,kinesthetic"`

	// Telemetry is accepted for compatibility. The server does not store, log
	// or export it, and it has no effect on the plan.
	Telemetry *Telemetry `json:"telemetry,omitempty"`
}

// Telemetry holds client-side diagnostics that an AdaptivePlanRequest may carry.
// The server accepts the object for compatibility; it does not store, log or
// export it, and it has no effect on the reasoning logic.
type Telemetry struct {
	// SessionID is a client-generated correlation identifier.
	SessionID string `json:"session_id" example:"sess-a1b2c3"`

	// TimestampUnix is the Unix epoch (seconds) at which the client created the request.
	TimestampUnix int64 `json:"timestamp_unix" example:"1713340800"`

	// DurationMs records how long the client spent on the assessment before requesting a plan.
	DurationMs float64 `json:"duration_ms,omitempty" example:"12345.6"`

	// ClientVersion identifies the frontend application version for compatibility tracking.
	ClientVersion string `json:"client_version,omitempty" example:"2.4.1"`
}

// GraphTuple is the domain representation of a single knowledge-graph triple
// in Subject-Relation-Object (SRO) form. The AxiomEngine models all
// curriculum prerequisite relationships as directed edges of this type.
//
// Example: {Subject: "Polymorphism", Relation: "depends_on", Object: "Inheritance"}
// denotes that mastering Polymorphism requires prior mastery of Inheritance.
type GraphTuple struct {
	// Subject is the source node of the directed edge.
	Subject string `json:"subject" example:"Polymorphism"`

	// Relation is the labeled edge type. Common values: "depends_on", "is_a".
	Relation string `json:"relation" example:"depends_on"`

	// Object is the target node of the directed edge.
	Object string `json:"object" example:"Inheritance"`
}

// PlanResponse is the top-level envelope returned by POST /api/v1/adaptive-plan.
// It contains the ordered list of study items produced by the reasoning pipeline
// together with a metadata block exposing internal pipeline telemetry.
type PlanResponse struct {
	// StudentID is echoed from the request for client-side correlation.
	StudentID string `json:"student_id" validate:"required" example:"student-42"`

	// CourseID is echoed from the request for client-side correlation.
	CourseID string `json:"course_id" validate:"required" example:"cs101"`

	// Items is the ordered sequence of study items, priority-sorted (1 = study first).
	Items []PlanItem `json:"items" validate:"required"`

	// Meta exposes internal pipeline metrics for observability dashboards.
	// Serialized under the "_meta" key to distinguish it from domain data.
	Meta PipelineMeta `json:"_meta" validate:"required"`
}

// UsesModel reports whether a model wrote a part of the plan. Such a plan is never refused
// for its size, because its calls would be lost.
func (p PlanResponse) UsesModel() bool { return p.Meta.ItemsGenerated > 0 }

// The values of ExplanationSource and ResourcesSource in a PlanItem.
const (
	SourceModel    = "model"
	SourceApproved = "approved"
)

// PlanItem represents a single actionable study unit within an adaptive plan.
// Each item maps to a node in the knowledge graph and has learning resources
// from the curriculum or the LLM.
type PlanItem struct {
	// Topic is the knowledge-graph node name this item targets.
	Topic string `json:"topic" validate:"required" example:"Polymorphism"`

	// Priority determines the recommended study order. 1 = highest priority
	// (study first). Included prerequisites precede their dependent topics.
	Priority int `json:"priority" validate:"required" example:"1"`

	// PrerequisiteChain lists the ordered prerequisite path leading to this
	// topic, extracted from the knowledge graph via topological sort.
	PrerequisiteChain []string `json:"prerequisite_chain" validate:"required" example:"Variables,Objects,Classes,Inheritance"`

	// Explanation is a short text about the topic: the one that the operator
	// approved in the curriculum, unchanged, or else a rationale generated by the
	// LLM. It contains at most 1000 runes. The opt-in display policy preserves
	// contextual joiners in a text of the LLM.
	Explanation string `maxLength:"1000" json:"explanation" validate:"required" example:"Polymorphism allows objects to be treated as instances of their parent class."`

	// ExplanationSource says where the explanation comes from: "approved" for a text
	// that the operator approved in the curriculum, "model" for a text of a language
	// model. Other values can follow. A plan always has it, except one that a version
	// before 0.10.0 stored for an Idempotency-Key.
	ExplanationSource string `json:"explanation_source,omitempty" jsonschema:"Where the explanation comes from: approved for a text of the curriculum, model for a text of a language model. Other values can follow" example:"model"`

	// Resources contains 0-3 learning resources. A topic with approved links in the
	// curriculum has only these, otherwise the links come from the LLM. Links of the
	// LLM match the VARK profile of the request, approved links if at least one does.
	// Without a profile, links of every type are allowed.
	Resources []Resource `json:"resources" validate:"required,max=3"`

	// ResourcesSource says where the links come from: "approved" for links that the
	// operator approved in the curriculum, "model" for links of a language model.
	// Other values can follow. It is absent if the item has no links.
	ResourcesSource string `json:"resources_source,omitempty" jsonschema:"Where the links come from: approved for links of the curriculum, model for links of a language model; absent without links. Other values can follow" example:"model"`
}

// Resource describes a single learning asset recommended within a PlanItem.
// Each ResourceType belongs to one VARK profile.
type Resource struct {
	// Title is a name of at most 200 runes. The opt-in display policy preserves contextual joiners.
	Title string `maxLength:"200" json:"title" validate:"required" example:"Polymorphism in Java – Visual Guide"`

	// URL is an absolute HTTP(S) link without userinfo, at most 2048 characters.
	URL string `maxLength:"2048" json:"url" validate:"required" example:"https://example.com/polymorphism-visual"`

	// ResourceType has one of these values, which belong to these VARK profiles:
	//   kinesthetic: "exercise", "lab", "coding-challenge"
	//   visual:      "video", "diagram", "infographic"
	//   auditory:    "podcast", "lecture", "audio-course"
	//   read_write:  "article", "textbook", "documentation"
	ResourceType string `json:"resource_type" validate:"required" example:"video" enums:"video,diagram,infographic,podcast,lecture,audio-course,article,textbook,documentation,exercise,lab,coding-challenge"`
}

// PipelineMeta exposes internal performance and correctness metrics from
// a single execution of the reasoning pipeline. It is embedded in every
// PlanResponse under the "_meta" key for observability and SLA monitoring.
type PipelineMeta struct {
	// SubgraphTuples is the number of knowledge-graph triples extracted
	// by the BFS subgraph traversal for the given failed topics.
	SubgraphTuples int `json:"subgraph_tuples" validate:"required" example:"12"`

	// TopicsProcessed is the count of failed topics in the plan, also of those
	// that needed no LLM call because their explanations are approved.
	TopicsProcessed int `json:"topics_processed" validate:"required" example:"2"`

	// ItemsGenerated is the total number of study items returned across
	// all per-topic LLM calls before deduplication. It is 0 without a call.
	ItemsGenerated int `json:"items_generated" validate:"required" example:"6"`

	// ItemsValidated is the count of study items remaining after the
	// graph validation stage retains requested topics and their prerequisites.
	ItemsValidated int `json:"items_after_validation" validate:"required" example:"5"`

	// ItemsDropped counts distinct items outside the requested prerequisite closure.
	ItemsDropped int `json:"items_dropped" validate:"required" example:"1"`

	// ItemsSkippedMastered counts distinct mastered prerequisites excluded from study.
	ItemsSkippedMastered int `json:"items_skipped_mastered,omitempty" example:"2"`

	// PrerequisitesMissing counts distinct prerequisites that were requested from
	// the model and have no study item in the plan.
	PrerequisitesMissing int `json:"prerequisites_missing,omitempty" example:"1"`

	// ResourcesUnreachable counts the links of the model that the link check removed from
	// the items of the plan, including those above the limit for one plan.
	ResourcesUnreachable int `json:"resources_unreachable,omitempty" example:"1"`

	// LLMLatencyMs is the wall-clock time (milliseconds) spent waiting
	// for all parallel LLM calls to complete.
	LLMLatencyMs int64 `json:"llm_latency_ms" validate:"required" example:"3240"`

	// TotalLatencyMs is the end-to-end pipeline duration (milliseconds)
	// from request receipt to response serialization.
	TotalLatencyMs int64 `json:"total_latency_ms" validate:"required" example:"3312"`
}

// VisualNode represents a single concept node in the Cognitive Shadow Graph
// visualization. CognitiveState drives frontend rendering (e.g., color-coding
// in a Cytoscape.js or D3.js force-directed layout).
type VisualNode struct {
	// ID is the unique identifier for this node, equal to the knowledge-graph node name.
	ID string `json:"id" validate:"required" example:"Polymorphism"`

	// Label is the human-readable display text for the node.
	Label string `json:"label" validate:"required" example:"Polymorphism"`

	// CognitiveState indicates the student's cognitive state for this concept.
	// Possible values:
	//   "failed"   -- the student explicitly failed this topic.
	//   "learning" -- this topic is a prerequisite of a failed topic.
	//   "mastered" -- in the learner history.
	//   "unassessed" -- no evidence either way, also when no history is sent.
	CognitiveState string `json:"cognitive_state" validate:"required" example:"failed" enums:"failed,learning,mastered,unassessed"`
}

// VisualEdge represents a directed relationship between two nodes in the
// Cognitive Shadow Graph. Source and Target correspond to VisualNode IDs.
type VisualEdge struct {
	// Source is the ID of the originating node (the dependent concept).
	Source string `json:"source" validate:"required" example:"Polymorphism"`

	// Target is the ID of the destination node (the prerequisite concept).
	Target string `json:"target" validate:"required" example:"Inheritance"`

	// Relation is the edge label (e.g., "depends_on", "is_a").
	Relation string `json:"relation" validate:"required" example:"depends_on"`
}

// CognitiveGraphResponse is the payload returned by the
// GET /api/v1/tutor/student/:student_id/cognitive-graph endpoint.
// It provides a filtered, frontend-ready graph topology compatible with
// Cytoscape.js and D3.js visualization libraries. Only nodes with at least
// one edge in the filtered subgraph are included (no orphan nodes).
type CognitiveGraphResponse struct {
	// Nodes contains the filtered concept nodes, each annotated
	// with the student's cognitive state.
	Nodes []VisualNode `json:"nodes" validate:"required"`

	// Edges contains directed relationships between nodes in the subgraph.
	Edges []VisualEdge `json:"edges" validate:"required"`
}

// ErrorResponse is the JSON envelope for HTTP errors.
type ErrorResponse struct {
	// Error is a machine-readable error code (e.g., "validation_error",
	// "rate_limit_exceeded", "service_unavailable").
	Error string `json:"error" validate:"required" example:"validation_error"`

	// Details provides a human-readable explanation of the error cause.
	// Omitted when empty.
	Details string `json:"details,omitempty" example:"failed_topics must contain at least one topic"`
}

// HealthResponse is the payload returned by GET /livez, /readyz and /health.
type HealthResponse struct {
	// Status is "ok", or "draining" when GET /readyz returns HTTP 503 during shutdown.
	Status string `json:"status" validate:"required" example:"ok"`
}
