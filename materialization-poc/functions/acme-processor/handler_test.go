package main

// This file's test - one of the only files the function author maintains
// (kalf.yaml, handler.go, handler_test.go). Written once at creation,
// never regenerated.

import (
	"context"
	"testing"

	"vendor.com/kalfda/go-runtime/event"
)

func TestHandle(t *testing.T) {
	res, err := Handle(context.Background(), event.Event{
		Type: "com.acme.OrderShipped",
		Body: []byte("test payload"),
	})
	if err != nil {
		t.Fatalf("Handle failed: %v", err)
	}
	if res == "" {
		t.Fatal("Handle returned an empty result")
	}
	t.Logf("Handle returned: %s", res)
}
