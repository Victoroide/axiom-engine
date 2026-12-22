package server

import (
	"net/http"
	"strings"
	"testing"
)

func TestMissingPrerequisitesInJSONStreamAndReplay(t *testing.T) {
	const path, body = "/api/v1/adaptive-plan", `{"failed_topics":["Design Patterns"],"vark_profile":"visual"}`
	app := newTestApp(t, defaultConfig(t), nil, nil)
	key := map[string]string{"Idempotency-Key": "missing-prerequisites"}
	_, first := call(t, app, http.MethodPost, path, body, key)
	replay, replayed := call(t, app, http.MethodPost, path, body, key)
	if replay.Header.Get("Idempotent-Replayed") != "true" {
		t.Errorf("second answer is not a replay: %s", replayed)
	}
	_, stream := call(t, app, http.MethodPost, path+"/stream", body, nil)
	for name, answer := range map[string]string{"JSON": first, "replay": replayed, "stream": stream} {
		if !strings.Contains(answer, `"prerequisites_missing":7,`) {
			t.Errorf("%s answer has no count of 7: %s", name, answer)
		}
	}
}
