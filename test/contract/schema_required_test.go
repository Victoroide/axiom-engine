package contract_test

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

type schemaDefinition struct {
	Type       string                    `json:"type"`
	Required   []string                  `json:"required"`
	Properties map[string]schemaProperty `json:"properties"`
}

type schemaProperty struct {
	Enum     []string `json:"enum"`
	MinItems *int     `json:"minItems"`
	MaxItems *int     `json:"maxItems"`
	Minimum  *int     `json:"minimum"`
	Maximum  *int     `json:"maximum"`
	Default  *int     `json:"default"`
}

func loadDefinitions(t *testing.T) map[string]schemaDefinition {
	t.Helper()
	data, err := os.ReadFile("../../docs/swagger.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Definitions map[string]schemaDefinition `json:"definitions"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Definitions
}

func sorted(values []string) []string {
	out := append([]string{}, values...)
	sort.Strings(out)
	return out
}

func definitionName(t reflect.Type) string { return "domain." + t.Name() }

// walkStructs visits root and every struct type reachable through its fields.
func walkStructs(root reflect.Type, visit func(reflect.Type)) {
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type)
	walk = func(t reflect.Type) {
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct || seen[t] {
			return
		}
		seen[t] = true
		visit(t)
		for i := range t.NumField() {
			walk(t.Field(i).Type)
		}
	}
	walk(root)
}

func jsonFields(t reflect.Type) (all, withoutOmitempty []string) {
	for i := range t.NumField() {
		tag := t.Field(i).Tag.Get("json")
		name, options, _ := strings.Cut(tag, ",")
		if name == "" || name == "-" {
			continue
		}
		all = append(all, name)
		if !strings.Contains(","+options+",", ",omitempty,") {
			withoutOmitempty = append(withoutOmitempty, name)
		}
	}
	return all, withoutOmitempty
}

func TestSchemaRequestRequiredFields(t *testing.T) {
	defs := loadDefinitions(t)
	request, ok := defs[definitionName(reflect.TypeFor[domain.AdaptivePlanRequest]())]
	if !ok {
		t.Fatal("request definition is missing")
	}
	if got, want := sorted(request.Required), []string{"failed_topics"}; !reflect.DeepEqual(got, want) {
		t.Errorf("required=%v want=%v", got, want)
	}
	topics := request.Properties["failed_topics"]
	if topics.MinItems == nil || *topics.MinItems != 1 {
		t.Errorf("failed_topics minItems=%v want 1", topics.MinItems)
	}
	if topics.MaxItems != nil {
		t.Errorf("failed_topics maxItems=%d, the limit is configurable and must not be published", *topics.MaxItems)
	}
	telemetry := defs[definitionName(reflect.TypeFor[domain.Telemetry]())]
	if len(telemetry.Required) != 0 {
		t.Errorf("telemetry required=%v want none", telemetry.Required)
	}
}

// checkOptionalStyle checks the learning style of a request for a list of topics.
func checkOptionalStyle(t *testing.T, request schemaDefinition) {
	t.Helper()
	styles, _ := acceptedByCode(t)
	if got := request.Properties["vark_profile"].Enum; !reflect.DeepEqual(sorted(got), sorted(styles)) {
		t.Errorf("vark_profile enum=%v, want %v", got, styles)
	}
}

func TestSchemaNextTopicsRequest(t *testing.T) {
	request, ok := loadDefinitions(t)[definitionName(reflect.TypeFor[domain.NextTopicsRequest]())]
	if !ok {
		t.Fatal("next topics request definition is missing")
	}
	if len(request.Required) != 0 {
		t.Errorf("required=%v, every field is optional", request.Required)
	}
	checkOptionalStyle(t, request)
	for _, name := range []string{"mastered_topics", "target_topics", "limit"} {
		if _, ok := request.Properties[name]; !ok {
			t.Errorf("property %q is missing", name)
		}
	}
	for _, name := range []string{"mastered_topics", "target_topics"} {
		if property := request.Properties[name]; property.MaxItems != nil {
			t.Errorf("%s maxItems=%d, the limit is configurable and must not be published", name, *property.MaxItems)
		}
	}
	limit := request.Properties["limit"]
	if limit.Minimum == nil || *limit.Minimum != 1 || limit.Maximum == nil || *limit.Maximum != service.MaxNextTopicsLimit || limit.Default == nil || *limit.Default != service.DefaultNextTopicsLimit {
		t.Errorf("limit schema=%+v, want minimum 1, maximum %d and default %d", limit, service.MaxNextTopicsLimit, service.DefaultNextTopicsLimit)
	}
}

func TestSchemaStudyOrderRequest(t *testing.T) {
	request, ok := loadDefinitions(t)[definitionName(reflect.TypeFor[domain.StudyOrderRequest]())]
	if !ok {
		t.Fatal("study order request definition is missing")
	}
	if !reflect.DeepEqual(request.Required, []string{"target_topics"}) || len(request.Properties) != 3 {
		t.Errorf("required=%v properties=%v, want target_topics required, mastered_topics and vark_profile optional", request.Required, request.Properties)
	}
	checkOptionalStyle(t, request)
	targets, mastered := request.Properties["target_topics"], request.Properties["mastered_topics"]
	if targets.MinItems == nil || *targets.MinItems != 1 {
		t.Errorf("target_topics minItems=%v, want 1", targets.MinItems)
	}
	if targets.MaxItems != nil || mastered.MaxItems != nil {
		t.Error("the limits of the lists are configurable and must not be published")
	}
}

func TestSchemaTopicCheckRequest(t *testing.T) {
	request, ok := loadDefinitions(t)[definitionName(reflect.TypeFor[domain.TopicCheckRequest]())]
	if !ok {
		t.Fatal("topic check request definition is missing")
	}
	if !reflect.DeepEqual(request.Required, []string{"failed_topics"}) || len(request.Properties) != 2 {
		t.Errorf("required=%v properties=%v, want failed_topics required and mastered_topics optional", request.Required, request.Properties)
	}
	failed, mastered := request.Properties["failed_topics"], request.Properties["mastered_topics"]
	if failed.MinItems == nil || *failed.MinItems != 1 {
		t.Errorf("failed_topics minItems=%v, want 1", failed.MinItems)
	}
	if failed.MaxItems != nil || mastered.MaxItems != nil {
		t.Error("the limits of the lists are configurable and must not be published")
	}
}

func TestSchemaResponseRequiredFields(t *testing.T) {
	defs := loadDefinitions(t)
	covered := map[string]bool{}
	walkStructs(reflect.TypeFor[domain.AdaptivePlanRequest](), func(t reflect.Type) { covered[definitionName(t)] = true })
	covered[definitionName(reflect.TypeFor[domain.NextTopicsRequest]())] = true
	covered[definitionName(reflect.TypeFor[domain.StudyOrderRequest]())] = true
	covered[definitionName(reflect.TypeFor[domain.TopicCheckRequest]())] = true
	roots := []reflect.Type{
		reflect.TypeFor[domain.PlanResponse](),
		reflect.TypeFor[domain.CognitiveGraphResponse](),
		reflect.TypeFor[domain.TopicsResponse](),
		reflect.TypeFor[domain.TopicPathResponse](),
		reflect.TypeFor[domain.NextTopicsResponse](),
		reflect.TypeFor[domain.StudyOrderResponse](),
		reflect.TypeFor[domain.TopicCheckResponse](),
		reflect.TypeFor[domain.ErrorResponse](),
		reflect.TypeFor[domain.HealthResponse](),
	}
	for _, root := range roots {
		walkStructs(root, func(typ reflect.Type) {
			name := definitionName(typ)
			covered[name] = true
			if name == definitionName(reflect.TypeFor[domain.Telemetry]()) {
				return
			}
			def, ok := defs[name]
			if !ok {
				t.Errorf("%s has no definition", name)
				return
			}
			fields, want := jsonFields(typ)
			if got := sorted(def.Required); !reflect.DeepEqual(got, sorted(want)) {
				t.Errorf("%s required=%v want=%v", name, got, sorted(want))
			}
			for _, property := range fields {
				if _, ok := def.Properties[property]; !ok {
					t.Errorf("%s has no property %q", name, property)
				}
			}
		})
	}
	for name := range defs {
		if !covered[name] {
			t.Errorf("%s is not reachable from any type this test covers", name)
		}
	}
	item := defs[definitionName(reflect.TypeFor[domain.PlanItem]())]
	if resources := item.Properties["resources"]; resources.MaxItems == nil || *resources.MaxItems != 3 {
		t.Errorf("resources maxItems=%v want 3", resources.MaxItems)
	}
	// A closed list would break generated clients when another value follows.
	for _, name := range []string{"explanation_source", "resources_source"} {
		if source, ok := item.Properties[name]; !ok || source.Enum != nil {
			t.Errorf("%s present=%v enum=%v, want an open list", name, ok, source.Enum)
		}
	}
}

// acceptedByCode reads the values the service accepts from its own source:
// the learning styles from the switch in ValidateLearningStyle and the resource types
// per learning style from ResourceTypes.
func acceptedByCode(t *testing.T) (styles []string, kinds map[string][]string) {
	t.Helper()
	fset := token.NewFileSet()
	literals := func(node ast.Node) []string {
		var out []string
		ast.Inspect(node, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				value, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, value)
			}
			return true
		})
		return out
	}
	function := func(path, name string) *ast.FuncDecl {
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == name {
				return fn
			}
		}
		t.Fatalf("%s not found in %s", name, path)
		return nil
	}
	var profileSwitch *ast.SwitchStmt
	ast.Inspect(function("../../internal/service/validation.go", "ValidateLearningStyle"), func(n ast.Node) bool {
		if sw, ok := n.(*ast.SwitchStmt); ok && profileSwitch == nil {
			profileSwitch = sw
		}
		return profileSwitch == nil
	})
	if profileSwitch == nil {
		t.Fatal("no switch on the learning style in ValidateLearningStyle")
	}
	for _, clause := range profileSwitch.Body.List {
		for _, expr := range clause.(*ast.CaseClause).List {
			styles = append(styles, literals(expr)...)
		}
	}
	kinds = map[string][]string{}
	ast.Inspect(function("../../internal/domain/resource.go", "ResourceTypes"), func(n ast.Node) bool {
		clause, ok := n.(*ast.CaseClause)
		if !ok || len(clause.List) == 0 {
			return true
		}
		for _, expr := range clause.List {
			for _, style := range literals(expr) {
				for _, stmt := range clause.Body {
					kinds[style] = append(kinds[style], literals(stmt)...)
				}
			}
		}
		return true
	})
	return styles, kinds
}

func TestSchemaAllowedValuesMatchTheCode(t *testing.T) {
	defs := loadDefinitions(t)
	styles, kinds := acceptedByCode(t)
	if len(styles) == 0 || len(kinds) == 0 {
		t.Fatalf("read no values from the code: styles=%v kinds=%v", styles, kinds)
	}
	var every []string
	profiles := make([]string, 0, len(kinds))
	for profile, values := range kinds {
		profiles = append(profiles, profile)
		every = append(every, values...)
	}
	if !reflect.DeepEqual(sorted(profiles), sorted(styles)) {
		t.Errorf("learning styles differ between validation %v and resource types %v", sorted(styles), sorted(profiles))
	}
	request := defs[definitionName(reflect.TypeFor[domain.AdaptivePlanRequest]())]
	if got, want := sorted(request.Properties["vark_profile"].Enum), sorted(styles); !reflect.DeepEqual(got, want) {
		t.Errorf("vark_profile enum=%v want=%v", got, want)
	}
	resource := defs[definitionName(reflect.TypeFor[domain.Resource]())]
	if got, want := sorted(resource.Properties["resource_type"].Enum), sorted(every); !reflect.DeepEqual(got, want) {
		t.Errorf("resource_type enum=%v want=%v", got, want)
	}
	if len(every) != 12 || len(styles) != 4 {
		t.Errorf("read %d resource types and %d learning styles from the code, want 12 and 4", len(every), len(styles))
	}
}

func TestAllowedValuesReadFromTheCodeAreTheServerBehaviour(t *testing.T) {
	styles, kinds := acceptedByCode(t)
	for _, style := range styles {
		for _, kind := range kinds[style] {
			app := newApp(t, nil, func(_ context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
				return []domain.PlanItem{{Topic: req.Topic, Explanation: "Practice", Resources: []domain.Resource{{Title: "Practice", URL: "https://example.com/practice", ResourceType: kind}}}}, nil
			})
			body := `{"failed_topics":["Recursion"],"vark_profile":"` + style + `"}`
			resp := call(t, app, request(http.MethodPost, planPath, body), http.StatusOK, "")
			var plan domain.PlanResponse
			if err := json.Unmarshal(resp.Body, &plan); err != nil {
				t.Fatal(err)
			}
			if len(plan.Items) == 0 || len(plan.Items[0].Resources) != 1 || plan.Items[0].Resources[0].ResourceType != kind {
				t.Errorf("%s/%s was not kept: %s", style, kind, resp.Body)
			}
		}
	}
	app := newApp(t, nil, nil)
	for _, style := range []string{"tactile", "Visual", "VISUAL", " visual", "visual ", "read-write", ""} {
		body := `{"failed_topics":["Recursion"],"vark_profile":"` + style + `"}`
		call(t, app, request(http.MethodPost, planPath, body), http.StatusBadRequest, "validation_error")
	}
}

func TestRequiredRequestFieldsAreEnforced(t *testing.T) {
	app := newApp(t, nil, nil)
	for name, body := range map[string]string{
		"missing failed_topics": `{"vark_profile":"visual"}`,
		"empty failed_topics":   `{"failed_topics":[],"vark_profile":"visual"}`,
		"empty vark_profile":    `{"failed_topics":["Recursion"],"vark_profile":""}`,
	} {
		t.Run(name, func(t *testing.T) {
			call(t, app, request(http.MethodPost, planPath, body), http.StatusBadRequest, "validation_error")
		})
	}
}

func TestPlanWithoutUsableResourcesReturnsEmptyList(t *testing.T) {
	app := newApp(t, nil, func(_ context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
		return []domain.PlanItem{{Topic: req.Topic, Explanation: "Practice", Resources: []domain.Resource{{Title: "Wrong type", URL: "https://example.com/x", ResourceType: "podcast"}}}}, nil
	})
	resp := call(t, app, request(http.MethodPost, planPath, validBody), http.StatusOK, "")
	if !strings.Contains(string(resp.Body), `"resources":[]`) || strings.Contains(string(resp.Body), `"resources":null`) {
		t.Errorf("want \"resources\":[] and never null: %s", resp.Body)
	}
	if strings.Contains(string(resp.Body), "null") {
		t.Errorf("a required field is null: %s", resp.Body)
	}
}
