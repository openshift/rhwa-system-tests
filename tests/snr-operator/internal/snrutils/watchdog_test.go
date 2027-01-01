package snrutils

import (
	"slices"
	"testing"
)

func TestWatchdogsNotInactive(t *testing.T) {
	for name, testCase := range map[string]struct {
		listing  string
		expected []string
	}{
		"no watchdog":      {listing: "\n"},
		"all inactive":     {listing: "watchdog0=inactive\nwatchdog1=inactive\n"},
		"one active":       {listing: "watchdog0=inactive\nwatchdog1=active\n", expected: []string{"watchdog1=active"}},
		"unreadable state": {listing: "watchdog0=unknown\n", expected: []string{"watchdog0=unknown"}},
		"missing state":    {listing: "watchdog0=\nwatchdog1", expected: []string{"watchdog0=", "watchdog1"}},
	} {
		t.Run(name, func(t *testing.T) {
			if actual := WatchdogsNotInactive(testCase.listing); !slices.Equal(actual, testCase.expected) {
				t.Fatalf("expected %v, got %v", testCase.expected, actual)
			}
		})
	}
}
