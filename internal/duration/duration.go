// Package duration writes the durations of the CLI and reads them from a
// flag. A flag that takes a duration accepts a day unit, as in "30d", because
// policy durations such as a trust expiry are in days. The parser is
// github.com/safedep/dry/duration, so that every SafeDep tool reads a
// duration with the same rules.
package duration

import (
	"strings"
	"time"

	dryduration "github.com/safedep/dry/duration"
)

// Format writes a duration that dryduration.Parse reads back to the same
// value. It drops zero minutes and seconds, so 48 hours is "48h", not
// "48h0m0s". Tables use dry/tui/humanize instead.
func Format(d time.Duration) string {
	if d == 0 {
		return "0s"
	}
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// Value is a pflag value for a duration that accepts the day unit.
type Value struct {
	target *time.Duration
}

// NewValue sets *target to def and returns a flag value that writes to it.
func NewValue(target *time.Duration, def time.Duration) *Value {
	*target = def
	return &Value{target: target}
}

func (v *Value) String() string {
	if v == nil || v.target == nil {
		return ""
	}
	if *v.target == 0 {
		return ""
	}
	return Format(*v.target)
}

func (v *Value) Set(s string) error {
	d, err := dryduration.Parse(s)
	if err != nil {
		return err
	}
	*v.target = d
	return nil
}

func (v *Value) Type() string { return "duration" }
