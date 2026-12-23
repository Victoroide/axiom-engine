package config

import (
	"fmt"
	"strconv"
	"time"
)

// The functions below read one setting into target. An empty setting leaves
// target as it is.

func setBool(getenv func(string) string, key string, target *bool) error {
	switch getenv(key) {
	case "":
	case "true":
		*target = true
	case "false":
		*target = false
	default:
		return fmt.Errorf("%s must be true or false", key)
	}
	return nil
}

func setPositiveInt(getenv func(string) string, key string, target *int) error {
	value := getenv(key)
	if value == "" {
		return nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n <= 0 {
		return fmt.Errorf("%s must be a positive integer", key)
	}
	*target = n
	return nil
}

func setDuration(getenv func(string) string, key string, target *time.Duration, allowZero bool) error {
	value := getenv(key)
	if value == "" {
		return nil
	}
	d, err := time.ParseDuration(value)
	if err != nil || d < 0 || (d == 0 && !allowZero) {
		if allowZero {
			return fmt.Errorf("%s must be a non-negative duration", key)
		}
		return fmt.Errorf("%s must be a positive duration", key)
	}
	*target = d
	return nil
}
