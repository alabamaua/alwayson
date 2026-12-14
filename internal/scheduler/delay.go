package scheduler

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var delayRE = regexp.MustCompile(`^(\d+)\s*(s|sec|secs|second|seconds|m|min|mins|minute|minutes|h|hr|hrs|hour|hours|d|day|days)$`)

// ParseDelay accepts a Go duration (5m, 1h30m) or "<n> <unit>" such as
// "5 min", "2 hours", "1 day".
func ParseDelay(s string) (time.Duration, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if d, err := time.ParseDuration(s); err == nil {
		if d <= 0 {
			return 0, fmt.Errorf("delay must be positive")
		}
		return d, nil
	}
	m := delayRE.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("cannot read delay %q (use e.g. 5m, 2h, \"5 min\")", s)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("delay must be positive")
	}
	unit := time.Minute
	switch m[2][0] {
	case 's':
		unit = time.Second
	case 'h':
		unit = time.Hour
	case 'd':
		unit = 24 * time.Hour
	}
	return time.Duration(n) * unit, nil
}
