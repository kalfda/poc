package main

// This file is the ONLY thing the function author maintains.
// Note: no go.mod, no main(), no http server, no pinned dependencies.

import (
	"context"
	"fmt"
	"strings"

	"vendor.com/kalfda/go-runtime/event"
)

func Handle(_ context.Context, ev event.Event) (string, error) {
	return fmt.Sprintf("processed %s event (%d bytes): %s",
		ev.Type, len(ev.Body), strings.ToUpper(string(ev.Body))), nil
}
