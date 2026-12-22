package contract_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// The documented plan must be what the service returns when the model answers
// with the documented items.
func TestDocumentedPlanExample(t *testing.T) {
	_, router := loadContract(t)
	for _, file := range []string{"README.md", "docs/api.md"} {
		t.Run(file, func(t *testing.T) {
			data, err := fs.ReadFile(os.DirFS("../.."), file)
			if err != nil {
				t.Fatal(err)
			}
			_, example, found := strings.Cut(string(data), "localhost:8080"+planPath+" \\\n")
			_, example, hasBody := strings.Cut(example, "-d '")
			body, example, hasEnd := strings.Cut(example, "'\n```")
			_, example, hasAnswer := strings.Cut(example, "\n{\n")
			answer, _, hasAnswerEnd := strings.Cut(example, "\n}\n```")
			if !found || !hasBody || !hasEnd || !hasAnswer || !hasAnswerEnd {
				t.Fatal("no plan example")
			}
			var want domain.PlanResponse
			documented := json.NewDecoder(strings.NewReader("{" + answer + "}"))
			documented.DisallowUnknownFields()
			if err := documented.Decode(&want); err != nil {
				t.Fatal(err)
			}
			app := newApp(t, nil, func(context.Context, service.TopicRequest) ([]domain.PlanItem, error) {
				return want.Items, nil
			})
			req := request(http.MethodPost, planPath, body)
			resp := call(t, app, req, http.StatusOK, "")
			validateResponse(t, router, req, resp)
			var got domain.PlanResponse
			if err := json.Unmarshal(resp.Body, &got); err != nil {
				t.Fatal(err)
			}
			got.Meta.LLMLatencyMs, got.Meta.TotalLatencyMs = want.Meta.LLMLatencyMs, want.Meta.TotalLatencyMs
			if !reflect.DeepEqual(got, want) {
				t.Errorf("service returns %s, documented is %+v", resp.Body, want)
			}
		})
	}
}
