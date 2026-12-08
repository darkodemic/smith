package config

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ParseWindow reads an image_refresh.window, "HH:MM-HH:MM" in local time,
// into offsets from midnight. The end may be earlier than the start, for a
// window that wraps midnight; an empty window or one with no length is an
// error.
func ParseWindow(s string) (start, end time.Duration, err error) {
	from, to, ok := strings.Cut(strings.TrimSpace(s), "-")
	if !ok {
		return 0, 0, fmt.Errorf("must be HH:MM-HH:MM, got %q", s)
	}
	if start, err = clockOffset(from); err != nil {
		return 0, 0, fmt.Errorf("start %w", err)
	}
	if end, err = clockOffset(to); err != nil {
		return 0, 0, fmt.Errorf("end %w", err)
	}
	if start == end {
		return 0, 0, fmt.Errorf("%q has no length", s)
	}
	return start, end, nil
}

func clockOffset(s string) (time.Duration, error) {
	hh, mm, ok := strings.Cut(strings.TrimSpace(s), ":")
	if !ok || len(hh) != 2 || len(mm) != 2 {
		return 0, fmt.Errorf("must be HH:MM, got %q", s)
	}
	h, errH := strconv.Atoi(hh)
	m, errM := strconv.Atoi(mm)
	if errH != nil || errM != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, fmt.Errorf("must be a time of day HH:MM, got %q", s)
	}
	return time.Duration(h)*time.Hour + time.Duration(m)*time.Minute, nil
}

// sortedKeys keeps validation messages in a stable order.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
