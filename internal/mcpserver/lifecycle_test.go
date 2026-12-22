package mcpserver

import (
	"context"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

func TestLifecycleCancelsToolWork(t *testing.T) {
	lifecycle := NewLifecycle(t.Context())
	defer lifecycle.Cancel()
	entered, canceled := make(chan struct{}), make(chan struct{})
	client := session(t, func(ctx context.Context, _ service.TopicRequest) ([]domain.PlanItem, error) {
		close(entered)
		<-ctx.Done()
		close(canceled)
		return nil, ctx.Err()
	}, lifecycle.Middleware)
	type reply struct {
		result *mcp.CallToolResult
		err    error
	}
	shuttingDown := domain.ErrorResponse{Error: "service_unavailable", Details: "server shutting down"}
	done := make(chan reply, 1)
	go func() {
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "generate_study_plan", Arguments: map[string]any{"failed_topics": []string{"Recursion"}, "vark_profile": "visual"}})
		done <- reply{result, err}
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("provider not called")
	}
	drained := lifecycle.StopAccepting()
	select {
	case <-drained:
		t.Fatal("active call was not tracked")
	case <-canceled:
		t.Fatal("work canceled before deadline")
	default:
	}
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_topics", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("new call during drain: %v", err)
	}
	if failure := failureOf(t, result); failure != shuttingDown {
		t.Fatalf("new call during drain: %+v", failure)
	}
	lifecycle.Cancel()
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("provider context did not observe shutdown")
	}
	select {
	case <-drained:
	case <-time.After(time.Second):
		t.Fatal("canceled call did not drain")
	}
	call := <-done
	if call.err != nil {
		t.Fatal(call.err)
	}
	if failure := failureOf(t, call.result); failure != shuttingDown {
		t.Fatalf("call that shutdown cut off: %+v", failure)
	}
	if lifecycle.StopAccepting() != drained {
		t.Fatal("drain channel changed")
	}
}
