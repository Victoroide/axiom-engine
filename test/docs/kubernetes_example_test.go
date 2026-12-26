package docs_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/Victoroide/axiom-engine/internal/config"
)

// shutdownReserve is what the guide adds to the drain delay and the shutdown timeout.
const shutdownReserve = 5 * time.Second

var deploymentManifestRe = regexp.MustCompile("(?s)```yaml\n(apiVersion: apps/v1\nkind: Deployment\n.*?)\n---\n(.*?)```")

// The command that creates the secret, and the numbers that the text explains.
var (
	secretCommandRe = regexp.MustCompile(`kubectl create secret generic (\S+) \\\n  --from-literal=AXIOM_INTERNAL_TOKEN=`)
	drainDelayRe    = regexp.MustCompile("\\*\\*`SHUTDOWN_DRAIN_DELAY`, (\\d+) seconds:")
	memoryRe        = regexp.MustCompile(`\*\*Memory, (\d+) MiB:\*\*`)
	gracePeriodRe   = regexp.MustCompile("\\*\\*`terminationGracePeriodSeconds`, (\\d+) seconds:")
)

type probe struct {
	HTTPGet struct {
		Path string `yaml:"path"`
		Port int    `yaml:"port"`
	} `yaml:"httpGet"`
}

type deploymentManifest struct {
	Spec struct {
		Selector struct {
			MatchLabels map[string]string `yaml:"matchLabels"`
		} `yaml:"selector"`
		Template struct {
			Metadata struct {
				Labels map[string]string `yaml:"labels"`
			} `yaml:"metadata"`
			Spec struct {
				GracePeriodSeconds int `yaml:"terminationGracePeriodSeconds"`
				Containers         []struct {
					EnvFrom []struct {
						SecretRef struct {
							Name string `yaml:"name"`
						} `yaml:"secretRef"`
					} `yaml:"envFrom"`
					Env []struct {
						Name  string `yaml:"name"`
						Value string `yaml:"value"`
					} `yaml:"env"`
					LivenessProbe  probe `yaml:"livenessProbe"`
					ReadinessProbe probe `yaml:"readinessProbe"`
					Resources      struct {
						Limits   map[string]string `yaml:"limits"`
						Requests map[string]string `yaml:"requests"`
					} `yaml:"resources"`
				} `yaml:"containers"`
			} `yaml:"spec"`
		} `yaml:"template"`
	} `yaml:"spec"`
}

type serviceManifest struct {
	Spec struct {
		Selector map[string]string `yaml:"selector"`
		Ports    []struct {
			TargetPort int `yaml:"targetPort"`
		} `yaml:"ports"`
	} `yaml:"spec"`
}

// TestKubernetesExampleFitsDefaults holds the numbers of the example against the
// settings that the service derives from it.
func TestKubernetesExampleFitsDefaults(t *testing.T) {
	guide, err := os.ReadFile(filepath.Join("..", "..", "docs", "deployment.md"))
	if err != nil {
		t.Fatal(err)
	}
	blocks := deploymentManifestRe.FindAllSubmatch(guide, -1)
	if len(blocks) != 1 {
		t.Fatalf("docs/deployment.md has %d Deployment examples, want 1", len(blocks))
	}
	var deployment deploymentManifest
	if err := yaml.Unmarshal(blocks[0][1], &deployment); err != nil {
		t.Fatal(err)
	}
	var service serviceManifest
	if err := yaml.Unmarshal(blocks[0][2], &service); err != nil {
		t.Fatal(err)
	}
	pod := deployment.Spec.Template
	if len(pod.Spec.Containers) != 1 {
		t.Fatalf("the example has %d containers, want 1", len(pod.Spec.Containers))
	}
	container := pod.Spec.Containers[0]

	// The token comes from the secret that the command before the example creates.
	secret := secretCommandRe.FindSubmatch(guide)
	if secret == nil || len(container.EnvFrom) != 1 || container.EnvFrom[0].SecretRef.Name != string(secret[1]) {
		t.Errorf("the pods read %+v, but the guide creates the secret %q", container.EnvFrom, secret)
	}
	env := map[string]string{"AXIOM_INTERNAL_TOKEN": strings.Repeat("t", 32)}
	for _, setting := range container.Env {
		env[setting.Name] = setting.Value
	}
	cfg, err := config.Load(func(name string) string { return env[name] })
	if err != nil {
		t.Fatalf("the service refuses the settings of the example: %v", err)
	}

	if cfg.ShutdownDrainDelay <= 0 {
		t.Error("the example sets no SHUTDOWN_DRAIN_DELAY")
	}
	grace := time.Duration(pod.Spec.GracePeriodSeconds) * time.Second
	if want := cfg.ShutdownDrainDelay + cfg.ShutdownTimeout + shutdownReserve; grace < want {
		t.Errorf("terminationGracePeriodSeconds is %s, want at least %s", grace, want)
	}
	for re, want := range map[*regexp.Regexp]time.Duration{drainDelayRe: cfg.ShutdownDrainDelay, gracePeriodRe: grace} {
		if text := re.FindSubmatch(guide); text == nil || string(text[1]) != strconv.Itoa(int(want.Seconds())) {
			t.Errorf("the text explains %q, but the example has %s", text, want)
		}
	}

	limit, memory := mebibytes(t, container.Resources.Limits["memory"]), mebibytes(t, env["GOMEMLIMIT"])
	if memory != limit*3/4 {
		t.Errorf("GOMEMLIMIT is %d MiB, want three quarters of the memory limit of %d MiB", memory, limit)
	}

	if text := memoryRe.FindSubmatch(guide); text == nil || string(text[1]) != strconv.Itoa(limit) {
		t.Errorf("the text explains %q, but the example has a limit of %d MiB", text, limit)
	}
	if request := mebibytes(t, container.Resources.Requests["memory"]); limit < 512 || request > limit {
		t.Errorf("the example requests %d MiB with a limit of %d MiB, want a limit of at least 512", request, limit)
	}

	port, err := strconv.Atoi(cfg.Port)
	if err != nil {
		t.Fatal(err)
	}
	for path, got := range map[string]probe{"/livez": container.LivenessProbe, "/readyz": container.ReadinessProbe} {
		if got.HTTPGet.Path != path || got.HTTPGet.Port != port {
			t.Errorf("probe asks %s on port %d, want %s on port %d", got.HTTPGet.Path, got.HTTPGet.Port, path, port)
		}
	}
	if len(service.Spec.Ports) != 1 || service.Spec.Ports[0].TargetPort != port {
		t.Errorf("the Service leads to %v, want port %d", service.Spec.Ports, port)
	}
	for kind, selector := range map[string]map[string]string{"Deployment": deployment.Spec.Selector.MatchLabels, "Service": service.Spec.Selector} {
		if len(selector) == 0 {
			t.Errorf("the %s selects no pods", kind)
		}
		for name, value := range selector {
			if pod.Metadata.Labels[name] != value {
				t.Errorf("the %s selects %s=%s, which the pods do not have", kind, name, value)
			}
		}
	}
}

// mebibytes reads the two spellings of the same unit: 512Mi and 384MiB.
func mebibytes(t *testing.T, value string) int {
	t.Helper()
	number := strings.TrimSuffix(strings.TrimSuffix(value, "B"), "Mi")
	size, err := strconv.Atoi(number)
	if err != nil || !slices.Contains([]string{number + "Mi", number + "MiB"}, value) {
		t.Fatalf("%q is no size in MiB", value)
	}
	return size
}
