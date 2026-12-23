package config

import "time"

// ResourceLinks controls the links of the model in plans: optional HTTP checks,
// and whether plans contain them at all.
type ResourceLinks struct {
	Enabled      bool
	Timeout      time.Duration
	ApprovedOnly bool
}

func loadResourceLinks(getenv func(string) string, c *Config) error {
	c.ResourceLinks.Timeout = 3 * time.Second
	if err := setBool(getenv, "RESOURCE_LINK_CHECK", &c.ResourceLinks.Enabled); err != nil {
		return err
	}
	if err := setBool(getenv, "RESOURCE_LINK_APPROVED_ONLY", &c.ResourceLinks.ApprovedOnly); err != nil {
		return err
	}
	return setDuration(getenv, "RESOURCE_LINK_TIMEOUT", &c.ResourceLinks.Timeout, false)
}
