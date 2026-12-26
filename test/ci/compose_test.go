package ci_test

import (
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const (
	composeServiceName = "axiom-engine"
	hostGateway        = "host.docker.internal:host-gateway"
)

type composeServiceSpec struct {
	ExtraHosts  []string `yaml:"extra_hosts"`
	Ports       []string `yaml:"ports"`
	ReadOnly    bool     `yaml:"read_only"`
	CapDrop     []string `yaml:"cap_drop"`
	SecurityOpt []string `yaml:"security_opt"`

	Environment map[string]string `yaml:"environment"`

	StopGracePeriod string        `yaml:"stop_grace_period"`
	HealthCheck     composeHealth `yaml:"healthcheck"`
}

type composeHealth struct {
	Test     []string `yaml:"test"`
	Interval string   `yaml:"interval"`
	Timeout  string   `yaml:"timeout"`
	Retries  int      `yaml:"retries"`
	Disable  bool     `yaml:"disable"`
}

type composeFile struct {
	Services map[string]composeServiceSpec `yaml:"services"`
}

func loadCompose(t *testing.T) composeServiceSpec {
	t.Helper()
	var file composeFile
	if err := yaml.Unmarshal([]byte(readRepoFile(t, "docker-compose.yml")), &file); err != nil {
		t.Fatalf("parse docker-compose.yml: %v", err)
	}
	service, ok := file.Services[composeServiceName]
	if !ok {
		t.Fatalf("docker-compose.yml has no service %q", composeServiceName)
	}
	return service
}

func TestComposeMapsTheDockerHost(t *testing.T) {
	service := loadCompose(t)
	if !slices.Contains(service.ExtraHosts, hostGateway) {
		t.Fatalf("extra_hosts = %v, want it to contain %q so the container reaches a model server on the host", service.ExtraHosts, hostGateway)
	}
}

func TestComposePublishesOnlyOnLoopback(t *testing.T) {
	service := loadCompose(t)
	if len(service.Ports) == 0 {
		t.Fatal("service publishes no port")
	}
	for _, port := range service.Ports {
		if !strings.HasPrefix(port, "127.0.0.1:") {
			t.Errorf("published port %q is not bound to 127.0.0.1", port)
		}
	}
}

// With an address from .env, the published port would not answer although the
// health check inside the container passes.
func TestComposeListensOnEveryAddress(t *testing.T) {
	if value, ok := loadCompose(t).Environment["HTTP_BIND_ADDR"]; !ok || value != "" {
		t.Errorf("HTTP_BIND_ADDR = %q, set = %t, want it set to the empty string", value, ok)
	}
}

func TestComposeRunsWithFewerRights(t *testing.T) {
	service := loadCompose(t)
	if !service.ReadOnly {
		t.Error("read_only = false, want true")
	}
	if !slices.Contains(service.CapDrop, "ALL") {
		t.Errorf("cap_drop = %v, want it to contain %q", service.CapDrop, "ALL")
	}
	if !slices.Contains(service.SecurityOpt, "no-new-privileges:true") {
		t.Errorf("security_opt = %v, want it to contain %q", service.SecurityOpt, "no-new-privileges:true")
	}
}
