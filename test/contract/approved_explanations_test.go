package contract_test

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// Answers with the longest explanation fit the API description, with links and
// without.
func TestApprovedExplanationsFitTheContract(t *testing.T) {
	data, err := os.ReadFile("../../examples/graphs/computer-science.json")
	if err != nil {
		t.Fatal(err)
	}
	longest := strings.Repeat("界", 1000)
	entries, err := json.Marshal([]map[string]any{
		{"topic": "Recursion", "explanation": longest, "resources": []domain.Resource{{Title: "T", URL: "https://approved.example", ResourceType: "video"}}},
		{"topic": "Functions", "explanation": longest},
	})
	if err != nil {
		t.Fatal(err)
	}
	g, err := graph.Decode(strings.NewReader(strings.TrimSuffix(string(entries), "]") + "," + strings.TrimSpace(string(data))[1:]))
	if err != nil {
		t.Fatal(err)
	}
	_, router := loadContract(t)
	app := linkedApp(t, g)
	for path, body := range map[string]string{
		planPath:              `{"failed_topics":["Recursion"],"vark_profile":"visual"}`,
		orderPath:             `{"target_topics":["Recursion"]}`,
		"/api/v1/topics/next": `{"mastered_topics":["Functions"],"limit":50}`,
	} {
		req := request(http.MethodPost, path, body)
		resp := call(t, app, req, http.StatusOK, "")
		validateResponse(t, router, req, resp)
		if !strings.Contains(string(resp.Body), `"explanation":"`+longest+`"`) {
			t.Errorf("%s has no approved explanation: %s", path, resp.Body)
		}
	}
}
