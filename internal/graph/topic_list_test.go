package graph

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

func topicListSnapshot(t *testing.T, root string) *Snapshot {
	t.Helper()
	s, err := decodeSnapshot(t.Context(), strings.NewReader(`[{"subject":"A \"<b>\" & \\ é","relation":"depends_on","object":"`+root+`"}]`))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestTopicListIsShared gives all callers one list, also the ones that come
// first together, and a new one after a reload.
func TestTopicListIsShared(t *testing.T) {
	c := NewCurriculum(topicListSnapshot(t, "Old Root"))
	for name, read := range map[string]func(*Snapshot, context.Context) ([]byte, error){"declared": (*Snapshot).TopicList, "sorted": (*Snapshot).SortedTopicList} {
		s := topicListSnapshot(t, "Root of "+name)
		lists := make([][]byte, 8)
		var wg sync.WaitGroup
		for i := range lists {
			wg.Go(func() { lists[i], _ = read(s, t.Context()) })
		}
		wg.Wait()
		for i, list := range lists {
			if len(list) == 0 || &list[0] != &lists[0][0] {
				t.Errorf("%s: caller %d has its own list of %d bytes", name, i, len(list))
			}
		}
		old, err := read(c.Current(), t.Context())
		if err != nil || !strings.Contains(string(old), "Old Root") {
			t.Errorf("%s: list %s: %v", name, old, err)
		}
	}
	if !c.Publish(topicListSnapshot(t, "New Root")) {
		t.Fatal("replacement failed")
	}
	if list, err := c.Current().TopicList(t.Context()); err != nil || !strings.Contains(string(list), "New Root") || strings.Contains(string(list), "Old Root") {
		t.Errorf("after the reload: %s: %v", list, err)
	}
}

// TestTopicListOutlivesACanceledCaller ends the first caller during its work. The
// next one still gets the whole list.
func TestTopicListOutlivesACanceledCaller(t *testing.T) {
	s := topicListSnapshot(t, "Root")
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if list, err := s.TopicList(canceled); list != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled caller got %s, %v", list, err)
	}
	want, err := json.Marshal(domain.TopicsResponse{Topics: s.Graph().Topics("")})
	if err != nil {
		t.Fatal(err)
	}
	if list, err := s.TopicList(t.Context()); err != nil || string(list) != string(want) {
		t.Errorf("list %s: %v, want %s", list, err, want)
	}
	if _, err := s.TopicList(canceled); !errors.Is(err, context.Canceled) {
		t.Errorf("a canceled caller got the finished list: %v", err)
	}
}
