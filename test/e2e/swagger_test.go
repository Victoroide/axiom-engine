//go:build e2e

package e2e_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/Victoroide/axiom-engine/internal/auth"
	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/server"
	"github.com/Victoroide/axiom-engine/internal/service"
)

type planner struct{}

func (planner) GenerateTopic(_ context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
	return []domain.PlanItem{{Topic: r.Topic, Explanation: "Practice " + r.Topic, PrerequisiteChain: r.PrerequisiteOrder, Resources: []domain.Resource{{Title: "Practice", URL: "https://example.com/practice", ResourceType: "diagram"}}}}, nil
}

func TestSwaggerTryItOut(t *testing.T) {
	token := uuid.NewString()
	cfg, err := config.Load(func(k string) string {
		if k == "AXIOM_INTERNAL_TOKEN" {
			return token
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	testSwaggerTryItOut(t, cfg, "InternalToken", token)
}

func TestSwaggerVerifiedTryItOut(t *testing.T) {
	const audience = "https://api.example/swagger"
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jwk := jose.JSONWebKey{Key: key, KeyID: "swagger-key", Algorithm: "ES256", Use: "sig"}
	keys, err := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{jwk.Public()}})
	if err != nil {
		t.Fatal(err)
	}
	jwks := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(keys)
	}))
	t.Cleanup(jwks.Close)
	issuer := jwks.URL + "/issuer"
	verifier, err := auth.New(auth.Config{
		Issuer: issuer, Audience: audience, JWKSURL: jwks.URL + "/keys",
		Algorithms: []string{"ES256"}, Claims: auth.ClaimMapping{Tenant: "tenant_id"},
		Transport: jwks.Client().Transport,
	})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: jwk}, (&jose.SignerOptions{}).WithType("at+jwt"))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{
		"iss": issuer, "aud": audience, "exp": time.Now().Add(5 * time.Minute).Unix(),
		"tenant_id": "swagger-tenant", "sub": "swagger-caller", "scope": "plan:generate graph:read",
	})
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	token, err := signed.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(func(key string) string {
		if key == "AXIOM_AUTH_DISABLED" {
			return "true"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg.AuthDisabled, cfg.VerifiedAuth = false, verifier
	testSwaggerTryItOut(t, cfg, "BearerAuth", "Bearer "+token)
}

func testSwaggerTryItOut(t *testing.T, cfg config.Config, scheme, credential string) {
	t.Helper()
	app := server.New(cfg, server.Dependencies{Graph: graph.NewInMemoryGraph(), Planner: planner{}, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- app.Listener(ln, fiber.ListenConfig{DisableStartupMessage: true}) }()
	t.Cleanup(func() {
		if err := app.ShutdownWithTimeout(3 * time.Second); err != nil {
			t.Error(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	l := launcher.New().Headless(true).NoSandbox(true).Set("disable-dev-shm-usage")
	if bin := os.Getenv("ROD_BROWSER_BIN"); bin != "" {
		l.Bin(bin)
	} else if bin, ok := launcher.LookPath(); ok {
		l.Bin(bin)
	}
	controlURL, err := l.Launch()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Cleanup)
	browser := rod.New().ControlURL(controlURL).MustConnect()
	t.Cleanup(func() {
		if err := browser.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	page := browser.Context(ctx).MustPage()
	t.Cleanup(func() { saveFailureArtifacts(t, page) })
	defer func() {
		if failure := recover(); failure != nil {
			text, readErr := page.Context(context.Background()).Timeout(3 * time.Second).Element("body")
			if readErr == nil {
				body, readErr := text.Text()
				if readErr == nil {
					t.Log(body)
				}
			}
			t.Errorf("browser interaction failed: %v", failure)
		}
	}()

	page.MustEvalOnNewDocument(`
		window.swaggerCSPViolations = [];
		document.addEventListener("securitypolicyviolation", event => {
			window.swaggerCSPViolations.push({
				directive: event.effectiveDirective,
				disposition: event.disposition,
				uri: event.blockedURI,
				policy: event.originalPolicy
			});
		});
	`)
	page.MustNavigate("http://" + ln.Addr().String() + "/swagger/index.html").MustWaitLoad()
	page.MustWait(`() => window.swaggerCSPViolations.some(event =>
		event.directive === "style-src-elem" && event.disposition === "enforce" &&
		event.uri.startsWith("https://fonts.googleapis.com/"))`)
	policy := page.MustEval(`() => window.swaggerCSPViolations.find(event =>
		event.uri.startsWith("https://fonts.googleapis.com/")).policy`).Str()
	for _, directive := range []string{"base-uri 'none'", "form-action 'self'"} {
		if !strings.Contains(policy, directive) {
			t.Errorf("CSP missing %q: %s", directive, policy)
		}
	}
	title := page.MustElement(".swagger-ui .info .title").MustWaitVisible().MustText()
	if !strings.Contains(title, "AxiomEngine API") {
		t.Fatal(title)
	}
	paths := []string{"/health", "/livez", "/readyz", "/api/v1/adaptive-plan", "/api/v1/adaptive-plan/stream", "/api/v1/tutor/student/{student_id}/cognitive-graph", "/api/v1/topics", "/api/v1/topics/next", "/api/v1/topics/order", "/api/v1/topics/check", "/api/v1/topics/{topic}/path"}
	for _, path := range paths {
		page.MustElement(`.opblock .opblock-summary-path[data-path="` + path + `"]`).MustWaitVisible()
	}
	if got := len(page.MustElements(".opblock")); got != len(paths) {
		t.Fatalf("got %d operations", got)
	}
	operation := func(path string) *rod.Element {
		return page.MustElement(`.opblock:has(.opblock-summary-path[data-path="` + path + `"])`)
	}
	expand := func(op *rod.Element) {
		op.MustElement(".opblock-summary-control").MustClick()
		op.MustWait(`() => this.querySelector(".try-out__btn") !== null`)
		op.MustElement(".try-out__btn").MustClick()
	}
	execute := func(op *rod.Element, status string, contains ...string) {
		op.MustWait(`() => this.querySelector("button.execute") !== null`)
		op.MustElement("button.execute").MustClick()
		op.MustWait(`() => this.querySelector(".live-responses-table tbody .response-col_status") !== null`)
		op.MustWait(`(status) => this.querySelector(".live-responses-table tbody .response-col_status")?.textContent.trim().split(/\s/)[0] === status`, status)
		text := op.MustElement(".live-responses-table tbody .response-col_description").MustText()
		for _, value := range contains {
			if !strings.Contains(text, value) {
				t.Fatalf("response does not contain %q: %s", value, text)
			}
		}
	}
	t.Log("health Try it out")
	health := operation("/health")
	expand(health)
	execute(health, "200", `"status": "ok"`)
	for _, path := range []string{"/livez", "/readyz"} {
		t.Log(path + " Try it out")
		op := operation(path)
		expand(op)
		execute(op, "200", `"status": "ok"`)
	}
	t.Log("plan unauthorized Try it out")
	plan := operation("/api/v1/adaptive-plan")
	expand(plan)
	plan.MustElement("textarea.body-param__text").MustSelectAllText().MustInput(`{"student_id":"student-42","course_id":"cs101","failed_topics":["Recursion","Polymorphism"],"vark_profile":"visual"}`)
	execute(plan, "401", "unauthorized")
	t.Log("authorize")
	page.MustElementR("button.authorize", "Authorize").MustClick()
	dialog := page.MustElement(".dialog-ux").MustWaitVisible()
	form := dialog.MustElementR(".auth-container", scheme)
	form.MustElement("input").MustInput(credential)
	form.MustElementR("button.authorize", "^Authorize$").MustClick()
	dialog.MustElementR("button", "^Close$").MustClick()
	t.Log("plan authorized Try it out")
	execute(plan, "200", "Recursion", "Polymorphism")

	t.Log("stream Try it out")
	stream := operation("/api/v1/adaptive-plan/stream")
	expand(stream)
	stream.MustElement("textarea.body-param__text").MustSelectAllText().MustInput(`{"student_id":"student-42","course_id":"cs101","failed_topics":["Recursion","Polymorphism"],"vark_profile":"visual"}`)
	execute(stream, "200", "event: topic", "event: plan", "Recursion", "Polymorphism")
	t.Log("cognitive Try it out")
	cognitive := operation("/api/v1/tutor/student/{student_id}/cognitive-graph")
	expand(cognitive)
	cognitive.MustElement(`tr[data-param-name="student_id"] input`).MustSelectAllText().MustInput("student-42")
	cognitive.MustElement(`tr[data-param-name="topics"] input`).MustSelectAllText().MustInput("Recursion,Polymorphism")
	cognitive.MustElement(`tr[data-param-name="target_topic"] input`).MustSelectAllText().MustInput("Recursion")
	execute(cognitive, "200", `"nodes"`, `"Recursion"`, `"edges"`)
	t.Log("next topics Try it out")
	next := operation("/api/v1/topics/next")
	expand(next)
	next.MustElement("textarea.body-param__text").MustSelectAllText().MustInput(`{"mastered_topics":["Variables","Objects","Classes"],"target_topics":["Design Patterns"]}`)
	execute(next, "200", `"Abstract Classes"`, `"Inheritance"`, `"total": 2`)
	t.Log("study order Try it out")
	order := operation("/api/v1/topics/order")
	expand(order)
	order.MustElement("textarea.body-param__text").MustSelectAllText().MustInput(`{"target_topics":["Recursion"]}`)
	execute(order, "200", `"Functions"`, `"Recursion"`)
	t.Log("topic check Try it out")
	check := operation("/api/v1/topics/check")
	expand(check)
	check.MustElement("textarea.body-param__text").MustSelectAllText().MustInput(`{"failed_topics":["Recursion"]}`)
	execute(check, "200", `"Functions"`, `"start_with": null`)
}

func saveFailureArtifacts(t *testing.T, page *rod.Page) {
	t.Helper()
	dir := os.Getenv("E2E_ARTIFACTS_DIR")
	if !t.Failed() || dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o750); err != nil { // #nosec G703 -- The test caller selects the artifact directory.
		t.Errorf("create browser artifact directory: %v", err)
		return
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Errorf("open browser artifact directory: %v", err)
		return
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	}()
	screenshot, err := page.Context(context.Background()).Timeout(5*time.Second).Screenshot(true, nil)
	if err != nil {
		t.Errorf("capture browser screenshot: %v", err)
	} else if err := root.WriteFile("page.png", screenshot, 0o600); err != nil {
		t.Errorf("write browser screenshot: %v", err)
	}
	html, err := page.Context(context.Background()).Timeout(5 * time.Second).HTML()
	if err != nil {
		t.Errorf("capture browser DOM: %v", err)
	} else if err := root.WriteFile("page.html", []byte(html), 0o600); err != nil {
		t.Errorf("write browser DOM: %v", err)
	}
}
