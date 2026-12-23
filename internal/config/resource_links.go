package config

import "time"

// ResourceLinks controls optional HTTP checks of recommended resources.
type ResourceLinks struct {
	Enabled bool
	Timeout time.Duration
}

func loadResourceLinks(getenv func(string) string, c *Config) error {
	c.ResourceLinks.Timeout = 3 * time.Second
	if err := setBool(getenv, "RESOURCE_LINK_CHECK", &c.ResourceLinks.Enabled); err != nil {
		return err
	}
	return setDuration(getenv, "RESOURCE_LINK_TIMEOUT", &c.ResourceLinks.Timeout, false)
}
