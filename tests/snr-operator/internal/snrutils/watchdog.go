package snrutils

import "strings"

// WatchdogsNotInactive returns the entries of a "name=state" listing, one watchdog per line, whose
// state is anything but "inactive". An unreadable state counts as not inactive, so a watchdog that
// could reset the node is never overlooked.
func WatchdogsNotInactive(listing string) []string {
	var notInactive []string

	for _, entry := range strings.Fields(listing) {
		if _, state, _ := strings.Cut(entry, "="); state != "inactive" {
			notInactive = append(notInactive, entry)
		}
	}

	return notInactive
}
