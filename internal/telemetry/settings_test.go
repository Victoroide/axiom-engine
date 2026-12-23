package telemetry

import (
	"strings"
	"testing"

	"go.opentelemetry.io/otel"

	"github.com/Victoroide/axiom-engine/internal/config"
)

func setupWith(t *testing.T, enabled bool, env map[string]string) error {
	t.Helper()
	return setupConfig(t, config.Config{Tracing: config.Tracing{Enabled: enabled}}, env)
}

func setupConfig(t *testing.T, cfg config.Config, env map[string]string) error {
	t.Helper()
	for _, name := range []string{
		"OTEL_TRACES_SAMPLER", "OTEL_TRACES_SAMPLER_ARG", "OTEL_RESOURCE_ATTRIBUTES",
		"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
	} {
		t.Setenv(name, "")
	}
	for name, value := range env {
		t.Setenv(name, value)
	}
	previous := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(previous) })
	previousPropagation := otel.GetTextMapPropagator()
	t.Cleanup(func() { otel.SetTextMapPropagator(previousPropagation) })
	shutdown, err := Setup(t.Context(), cfg)
	if err == nil {
		if err := shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	return err
}

func TestSetupRefusesTraceSettingsThatCannotWork(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"unknown sampler", map[string]string{"OTEL_TRACES_SAMPLER": "probability"}, "OTEL_TRACES_SAMPLER"},
		{"ratio as percent", map[string]string{"OTEL_TRACES_SAMPLER": "traceidratio", "OTEL_TRACES_SAMPLER_ARG": "10%"}, "OTEL_TRACES_SAMPLER_ARG"},
		{"ratio above one", map[string]string{"OTEL_TRACES_SAMPLER": "parentbased_traceidratio", "OTEL_TRACES_SAMPLER_ARG": "1.5"}, "OTEL_TRACES_SAMPLER_ARG"},
		{"ratio below zero", map[string]string{"OTEL_TRACES_SAMPLER": "traceidratio", "OTEL_TRACES_SAMPLER_ARG": "-0.1"}, "OTEL_TRACES_SAMPLER_ARG"},
		{"ratio not a number", map[string]string{"OTEL_TRACES_SAMPLER": "traceidratio", "OTEL_TRACES_SAMPLER_ARG": "NaN"}, "OTEL_TRACES_SAMPLER_ARG"},
		{"endpoint without scheme", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "collector:4318"}, "OTEL_EXPORTER_OTLP_ENDPOINT"},
		{"endpoint with another scheme", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "grpc://collector:4317"}, "OTEL_EXPORTER_OTLP_ENDPOINT"},
		{"endpoint without host", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http:///v1/traces"}, "OTEL_EXPORTER_OTLP_ENDPOINT"},
		{"traces endpoint without scheme", map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "//collector/v1/traces"}, "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"},
		{"traces endpoint that does not parse", map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": ":invalid"}, "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"},
		{"port out of range", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector:99999"}, "OTEL_EXPORTER_OTLP_ENDPOINT must have a port"},
		{"resource pair without value", map[string]string{"OTEL_RESOURCE_ATTRIBUTES": "a=b,"}, "OTEL_RESOURCE_ATTRIBUTES"},
		{"resource pair without equals sign", map[string]string{"OTEL_RESOURCE_ATTRIBUTES": "environment"}, "OTEL_RESOURCE_ATTRIBUTES"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := setupWith(t, true, tc.env)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v, want it to name %s", err, tc.want)
			}
		})
	}
}

func TestSetupErrorRepeatsNoEndpointValue(t *testing.T) {
	for _, value := range []string{"ftp://user:hunter2@collector.example:4318", "user:hunter2@collector.example:4318", "http://user:hunter2@/path"} {
		err := setupWith(t, true, map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": value})
		if err == nil {
			t.Fatalf("%s accepted", value)
		}
		for _, leaked := range []string{"hunter2", "collector.example", "user"} {
			if strings.Contains(err.Error(), leaked) {
				t.Fatalf("error repeats %q: %v", leaked, err)
			}
		}
	}
}

func TestSetupAcceptsWhatTheSDKUnderstands(t *testing.T) {
	for _, env := range []map[string]string{
		{"OTEL_TRACES_SAMPLER": "ALWAYS_ON"},
		{"OTEL_TRACES_SAMPLER": " always_off "},
		{"OTEL_TRACES_SAMPLER": "parentbased_always_on"},
		{"OTEL_TRACES_SAMPLER": "parentbased_always_off", "OTEL_TRACES_SAMPLER_ARG": "anything"},
		{"OTEL_TRACES_SAMPLER": "traceidratio"},
		{"OTEL_TRACES_SAMPLER": " TraceIDRatio ", "OTEL_TRACES_SAMPLER_ARG": " 0.25 "},
		{"OTEL_TRACES_SAMPLER": "parentbased_traceidratio", "OTEL_TRACES_SAMPLER_ARG": "0"},
		{"OTEL_TRACES_SAMPLER": "traceidratio", "OTEL_TRACES_SAMPLER_ARG": "1"},
		{"OTEL_TRACES_SAMPLER": "traceidratio", "OTEL_TRACES_SAMPLER_ARG": "1e-1"},
		{"OTEL_EXPORTER_OTLP_ENDPOINT": "HTTP://collector:4318"},
		{"OTEL_EXPORTER_OTLP_ENDPOINT": " https://collector.example/base/ "},
		{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://127.0.0.1:4318/v1/traces"},
		{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://127.0.0.1:4318/v1/traces", "OTEL_EXPORTER_OTLP_ENDPOINT": "collector:4317"},
		{"OTEL_EXPORTER_OTLP_ENDPOINT": " "},
		{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://:4318"},
		{"OTEL_RESOURCE_ATTRIBUTES": "a=b,c=d"},
		{"OTEL_RESOURCE_ATTRIBUTES": " a = b , c="},
	} {
		if err := setupWith(t, true, env); err != nil {
			t.Errorf("%v: %v", env, err)
		}
	}
}

func TestSetupChecksNothingWithTracingOff(t *testing.T) {
	err := setupWith(t, false, map[string]string{
		"OTEL_TRACES_SAMPLER": "probability", "OTEL_TRACES_SAMPLER_ARG": "10%",
		"OTEL_EXPORTER_OTLP_ENDPOINT": "collector:4318", "OTEL_RESOURCE_ATTRIBUTES": "a=b,",
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSetupWithLangSmithOnlyChecksWhatItUses(t *testing.T) {
	cfg := config.Config{LangSmith: config.LangSmith{Enabled: true, APIKey: "key", Endpoint: "http://127.0.0.1:1"}}
	if err := setupConfig(t, cfg, map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "collector:4317"}); err != nil {
		t.Errorf("an endpoint that is not used: %v", err)
	}
	if err := setupConfig(t, cfg, map[string]string{"OTEL_TRACES_SAMPLER": "probability"}); err == nil || !strings.Contains(err.Error(), "OTEL_TRACES_SAMPLER") {
		t.Errorf("sampler: err=%v", err)
	}
}

// Without an endpoint, the exporter gets the option for HTTP without TLS.
func TestEndpointOfOnlySpacesIsUnset(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", " ")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "\t")
	if name, value := otlpEndpoint(); value != "" {
		t.Fatalf("%s = %q, want no endpoint", name, value)
	}
}
