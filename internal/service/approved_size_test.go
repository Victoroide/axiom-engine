package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// No model call limits a plan of approved topics, and each of its items repeats the
// names of all topics before it.
func TestPlanLimitsApprovedItems(t *testing.T) {
	for topics, fits := range map[int]bool{300: true, 3000: false} {
		var file strings.Builder
		file.WriteByte('[')
		for i := range topics {
			fmt.Fprintf(&file, `{"subject":"Topic %d","relation":"is_a","object":"Topic %d"},{"topic":"Topic %d","explanation":"a"},`, i, i+1, i)
		}
		fmt.Fprintf(&file, `{"topic":"Topic %d","explanation":"a"}]`, topics)
		g, err := graph.Decode(strings.NewReader(file.String()))
		if err != nil {
			t.Fatal(err)
		}
		plan, err := NewReasoningService(g, nil, Options{MaxFailedTopics: 10}).GeneratePlan(context.Background(), domain.AdaptivePlanRequest{FailedTopics: []string{"Topic 0"}})
		var budget *PromptBudgetError
		if fits && (err != nil || len(plan.Items) != topics+1) || !fits && !errors.As(err, &budget) {
			t.Errorf("%d topics: %d items, %v", topics, len(plan.Items), err)
		}
	}
}

// An item with a text of the model repeats the names before it too. Here these are many
// approved topics that need no item with a long chain of their own.
func TestPlanLimitsTheChainsOfAllItems(t *testing.T) {
	const approved, parts, failed = 2000, 12, 10
	var file strings.Builder
	file.WriteString(`[{"topic":"Base","explanation":"a"}`)
	for i := range approved {
		name := fmt.Sprintf("Approved %04d %s", i, strings.Repeat("x", 60))
		fmt.Fprintf(&file, `,{"subject":"Base","relation":"is_a","object":"%s"},{"topic":"%s","explanation":"a"}`, name, name)
	}
	topics := make([]string, failed)
	for i := range topics {
		topics[i] = fmt.Sprintf("Open %d-0", i)
		for part := range parts {
			fmt.Fprintf(&file, `,{"subject":"Open %d-%d","relation":"is_a","object":"Open %d-%d"}`, i, part, i, part+1)
		}
		fmt.Fprintf(&file, `,{"subject":"Open %d-%d","relation":"is_a","object":"Base"}`, i, parts)
	}
	file.WriteByte(']')
	g, err := graph.Decode(strings.NewReader(file.String()))
	if err != nil {
		t.Fatal(err)
	}
	for count, fits := range map[int]bool{1: true, failed: false} {
		calls := 0
		planner := plannerFunc(func(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
			calls++
			items := make([]domain.PlanItem, 0, parts+1)
			for _, topic := range append(r.PrerequisiteOrder, r.Topic) {
				items = append(items, domain.PlanItem{Topic: topic, Explanation: "a"})
			}
			return items, nil
		})
		service := NewReasoningService(g, planner, Options{MaxFailedTopics: failed, MaxConcurrency: 1, LLMTimeout: time.Minute})
		plan, err := service.GeneratePlan(context.Background(), domain.AdaptivePlanRequest{FailedTopics: topics[:count]})
		var budget *PromptBudgetError
		if fits && (err != nil || len(plan.Items) != approved+1+parts+1) || !fits && (!errors.As(err, &budget) || calls != 0) {
			t.Errorf("%d topics: %d items after %d calls, %v", count, len(plan.Items), calls, err)
		}
	}
}

// The limit counts the names as they stand in the answer.
func TestChainBytesAreThoseOfTheEncoder(t *testing.T) {
	names := []string{"C & C++", "List<T>", `say \"hi\"`, `a\b`, "Recursión", "変数", "👨‍👩‍👧", strings.Repeat("<", 128)}
	encoded, err := json.Marshal(names)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := chainBytes(names), len(encoded)-len("[]")+len(","); got != want {
		t.Errorf("%d bytes, the encoder writes %d", got, want)
	}
}
