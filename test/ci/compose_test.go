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
	ExtraHosts []string `yaml:"extra_hosts"`
	Ports      []string `yaml:"ports"`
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
