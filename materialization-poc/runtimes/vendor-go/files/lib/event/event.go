// Package event defines the function handler contract of the vendor-go runtime.
package event

import "context"

// Event is the normalized event passed to the function.
type Event struct {
	Type   string            `json:"type"`
	Source string            `json:"source"`
	Body   []byte            `json:"body"`
	Meta   map[string]string `json:"meta"`
}

// Handler is what a user function implements.
type Handler func(ctx context.Context, ev Event) (string, error)
