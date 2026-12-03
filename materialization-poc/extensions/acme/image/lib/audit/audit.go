// Package audit is a managed library of the acme extension (composed per-function via kalf.yaml).
// Function code may import it; its version is managed by the lib-acme
// image, never pinned in any function repository.
package audit

import (
	"fmt"

	"vendor.com/kalfda/go-runtime/event"
)

// Record returns an audit-trail entry for an event (stand-in for e.g.
// pushing to a real audit service).
func Record(ev event.Event) string {
	return fmt.Sprintf("audit[%s from %s]", ev.Type, ev.Source)
}
