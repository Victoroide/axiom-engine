package docs_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Victoroide/axiom-engine/internal/config"
)

var stopTimeRe = regexp.MustCompile(`(?:--stop-timeout[ =]|docker stop -t |TimeoutStopSec=|stop_grace_period: )(\d+)`)

// A stop time below the default budget kills the process while plans still run.
func TestStopTimesLeaveRoomForPlans(t *testing.T) {
	cfg, err := config.Load(func(key string) string {
		return map[string]string{"AXIOM_INTERNAL_TOKEN": strings.Repeat("a", 32)}[key]
	})
	if err != nil {
		t.Fatal(err)
	}
	shortest := cfg.ShutdownDrainDelay + cfg.ShutdownTimeout + 5*time.Second
	files, err := filepath.Glob(filepath.Join("..", "..", "docs", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, file := range append(files, filepath.Join("..", "..", "README.md"), filepath.Join("..", "..", "docker-compose.yml")) {
		data, err := os.ReadFile(file) //nolint:gosec // The glob names only guides of this repository.
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			for _, match := range stopTimeRe.FindAllStringSubmatch(line, -1) {
				found++
				if seconds, err := strconv.Atoi(match[1]); err != nil || time.Duration(seconds)*time.Second < shortest {
					t.Errorf("%s:%d: %q is shorter than %s, the time that a stop can take with the default settings", filepath.Base(file), i+1, match[0], shortest)
				}
			}
		}
	}
	if found == 0 {
		t.Error("no stop time found in the guides")
	}
}
