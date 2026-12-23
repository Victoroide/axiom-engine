package telemetry

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// checkTraceSettings stops startup on settings that the SDK would otherwise
// ignore or that would only show up later as a failed export. It accepts what
// the SDK reads: sampler names in any case and padded with spaces, and a ratio
// only for the two ratio samplers. An error names the variable and never
// repeats an endpoint, which can hold a password. The endpoint matters only when
// the OTLP exporter is on.
func checkTraceSettings(otlp bool) error {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("OTEL_TRACES_SAMPLER"))) {
	case "", "always_on", "always_off", "parentbased_always_on", "parentbased_always_off":
	case "traceidratio", "parentbased_traceidratio":
		arg := strings.TrimSpace(os.Getenv("OTEL_TRACES_SAMPLER_ARG"))
		if ratio, err := strconv.ParseFloat(arg, 64); arg != "" && (err != nil || math.IsNaN(ratio) || ratio < 0 || ratio > 1) {
			return errors.New("OTEL_TRACES_SAMPLER_ARG must be a number from 0 to 1")
		}
	default:
		return errors.New("OTEL_TRACES_SAMPLER must be always_on, always_off, traceidratio, parentbased_always_on, parentbased_always_off or parentbased_traceidratio")
	}
	if !otlp {
		return nil
	}
	name, value := otlpEndpoint()
	if value == "" {
		return nil
	}
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s must be an http:// or https:// URL with a host", name)
	}
	if port, err := strconv.Atoi(u.Port()); u.Port() != "" && (err != nil || port < 1 || port > 65535) {
		return fmt.Errorf("%s must have a port from 1 to 65535", name)
	}
	return nil
}

// otlpEndpoint returns the variable that the SDK reads the address from, and its
// value. The traces endpoint replaces the general one, which is then not used.
func otlpEndpoint() (name, value string) {
	name = "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"
	if value = strings.TrimSpace(os.Getenv(name)); value == "" {
		name = "OTEL_EXPORTER_OTLP_ENDPOINT"
		value = strings.TrimSpace(os.Getenv(name))
	}
	return name, value
}
