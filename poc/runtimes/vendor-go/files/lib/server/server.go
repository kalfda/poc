// Package server is the managed HTTP server boilerplate of the vendor-go
// runtime (the "cross-cutting concerns" the function author never writes).
package server

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"

	"vendor.com/kalfda/go-runtime/event"
)

// ListenAndServe dispatches events by type to the registered handlers.
func ListenAndServe(addr string, dispatch map[string]event.Handler) {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		ev := event.Event{
			Type:   r.Header.Get("Ce-Type"),
			Source: r.Header.Get("Ce-Source"),
			Meta:   map[string]string{},
		}
		for k, vs := range r.Header {
			if len(vs) > 0 {
				ev.Meta[k] = vs[0]
			}
		}
		ev.Body = make([]byte, r.ContentLength)
		if r.ContentLength > 0 {
			if _, err := r.Body.Read(ev.Body); err != nil && err.Error() != "EOF" {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}

		h, ok := dispatch[ev.Type]
		if !ok {
			http.Error(w, "no handler for event type "+ev.Type, http.StatusNotAcceptable)
			return
		}
		resp, err := h(r.Context(), ev)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"result": resp})
	})
	log.Fatal(http.ListenAndServe(addr, mux))
}
