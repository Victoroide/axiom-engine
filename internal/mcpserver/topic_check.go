package mcpserver

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// TopicCheckInput selects what a learner failed and what the learner has
// mastered, with the result of every check so far.
type TopicCheckInput struct {
	FailedTopics   []string `json:"failed_topics" jsonschema:"Curriculum topics the learner failed, also in a check, named as in list_topics"`
	MasteredTopics []string `json:"mastered_topics,omitempty" jsonschema:"Topics the learner knows, also from a check; their prerequisites count as known too, unless one of them was failed"`
}

// addTopicCheck adds the tool that names the topic to check first.
func addTopicCheck(s *mcp.Server, cfg config.Config, curriculum *graph.Curriculum) {
	addTool(s, readOnlyTool("get_topic_to_check", "Get topic to check", "Name the one topic to test next, to find which prerequisite of a failed topic is missing. Use it only if the user wants to find that out and nobody knows what the learner has mastered. Test the learner on it, add it to mastered_topics or failed_topics and call again, until start_with names the topic to begin with. Then send known_topics as mastered_topics to get_study_order"), func(ctx context.Context, _ *mcp.CallToolRequest, in TopicCheckInput) (*mcp.CallToolResult, domain.TopicCheckResponse, error) {
		out, err := service.TopicCheckContext(ctx, domain.TopicCheckRequest{FailedTopics: in.FailedTopics, MasteredTopics: in.MasteredTopics}, cfg.MaxStudyOrderTargets(), cfg.Mastery.MaxTopics, curriculum.Current().Graph())
		return nil, out, toolError(ctx, err)
	})
}
