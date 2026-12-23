package config

import (
	"testing"
	"time"
)

func TestResourceLinkSettingsRejectInvalidValues(t *testing.T) {
	for _, tc := range []struct{ key, value string }{{"RESOURCE_LINK_CHECK", "yes"}, {"RESOURCE_LINK_CHECK", "TRUE"}, {"RESOURCE_LINK_APPROVED_ONLY", "1"}, {"RESOURCE_LINK_APPROVED_ONLY", "False"}, {"RESOURCE_LINK_TIMEOUT", "0s"}, {"RESOURCE_LINK_TIMEOUT", "-1s"}, {"RESOURCE_LINK_TIMEOUT", "soon"}} {
		if _, err := loadWithoutAuth(func(k string) string {
			if k == tc.key {
				return tc.value
			}
			return ""
		}); err == nil {
			t.Errorf("accepted %s=%q", tc.key, tc.value)
		}
	}
}

func TestResourceLinkDefaultsAndOverrides(t *testing.T) {
	for _, tc := range []struct {
		enabled, timeout, approvedOnly string
		want                           ResourceLinks
	}{
		{"", "", "", ResourceLinks{Timeout: 3 * time.Second}},
		{"true", "10ms", "", ResourceLinks{Enabled: true, Timeout: 10 * time.Millisecond}},
		{"", "", "true", ResourceLinks{Timeout: 3 * time.Second, ApprovedOnly: true}},
		{"false", "", "false", ResourceLinks{Timeout: 3 * time.Second}},
	} {
		got, err := loadWithoutAuth(func(k string) string {
			switch k {
			case "RESOURCE_LINK_CHECK":
				return tc.enabled
			case "RESOURCE_LINK_TIMEOUT":
				return tc.timeout
			case "RESOURCE_LINK_APPROVED_ONLY":
				return tc.approvedOnly
			}
			return ""
		})
		if err != nil || got.ResourceLinks != tc.want {
			t.Fatalf("config=%+v error=%v, want %+v", got.ResourceLinks, err, tc.want)
		}
	}
}
