package ir

import (
	"fmt"
	"strings"
	"time"
)

// TimeoutEnv overrides the index-generation time limit for the CLI and the
// guard's background build.
const TimeoutEnv = "RUNECHO_GENERATE_TIMEOUT"

// ParseTimeout reads a TimeoutEnv value as a GeneratorConfig.GenerateTimeout:
// empty is 0 (the caller's default), "0", "off" and "none" are Unbounded, and
// anything else must be a positive Go duration.
func ParseTimeout(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	switch strings.ToLower(raw) {
	case "":
		return 0, nil
	case "0", "off", "none":
		return Unbounded, nil
	}
	d, err := time.ParseDuration(raw)
	if err == nil && d <= 0 {
		err = fmt.Errorf("not positive")
	}
	if err != nil {
		return 0, err
	}
	return d, nil
}
