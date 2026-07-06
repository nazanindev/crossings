// Package server exposes the pipeline over HTTP: static assets, a one-shot
// state snapshot, and a Server-Sent Events stream that pushes a frame every
// time the pipeline broadcasts.
package server

import (
	"encoding/json"
	"log"
	"net/http"

	"github.com/nazanindev/crossings/internal/pipeline"
)

type Server struct {
	pipe   *pipeline.Pipeline
	webDir string
}

func New(pipe *pipeline.Pipeline, webDir string) *Server {
	return &Server{pipe: pipe, webDir: webDir}
}

// Handler wires the routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/events", s.events)
	mux.HandleFunc("/api/state", s.state)
	mux.Handle("/", http.FileServer(http.Dir(s.webDir)))
	return mux
}

// state returns the current world as JSON — a subscriber's starting point, and
// handy for `curl`-ing the pipeline.
func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.pipe.Snapshot())
}

// events streams snapshots as SSE. The browser's EventSource reconnects on
// drop, so there's no handshake to manage here — just subscribe, flush the
// current frame, then relay every broadcast until the client goes away.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := s.pipe.Subscribe()
	defer s.pipe.Unsubscribe(ch)

	// Send the current state right away so the map fills before the next tick.
	s.writeEvent(w, flusher, s.pipe.Snapshot())

	for {
		select {
		case <-r.Context().Done():
			return
		case snap, ok := <-ch:
			if !ok {
				return
			}
			s.writeEvent(w, flusher, snap)
		}
	}
}

func (s *Server) writeEvent(w http.ResponseWriter, f http.Flusher, snap pipeline.Snapshot) {
	data, err := json.Marshal(snap)
	if err != nil {
		return
	}
	if _, err := w.Write([]byte("data: ")); err != nil {
		return
	}
	if _, err := w.Write(data); err != nil {
		return
	}
	if _, err := w.Write([]byte("\n\n")); err != nil {
		return
	}
	f.Flush()
}

// LogRequests is a tiny access log used in main's middleware chain.
func LogRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/events" { // the SSE stream is long-lived; don't log per-frame
			log.Printf("%s %s", r.Method, r.URL.Path)
		}
		next.ServeHTTP(w, r)
	})
}
