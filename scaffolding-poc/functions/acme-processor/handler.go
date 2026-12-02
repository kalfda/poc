package main

// The ONLY files the function author maintains: kalf.yaml + handler.go.
// No go.mod, no main(), no server, no pinned versions - and no copy of the
// acme managed library: it is materialized by the runtime's Containerfile
// scaffold stage and merged into the generated go.mod by /bin/scaffold.

import (
	"context"
	"strings"

	"acme.com/lib-acme/audit"
	"vendor.com/kalfda/go-runtime/event"
)

func Handle(_ context.Context, ev event.Event) (string, error) {
	return audit.Record(ev) + ": " + strings.ToUpper(string(ev.Body)), nil
}
