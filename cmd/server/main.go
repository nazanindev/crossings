// Command server runs the Crossings pipeline and serves the live map.
//
//	go run ./cmd/server                 # demo feed — instant, offline, no keys
//	go run ./cmd/server -source live    # real OpenSky aircraft (+ WSF ferries if -wsf-key)
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nazanindev/crossings/internal/feed"
	"github.com/nazanindev/crossings/internal/model"
	"github.com/nazanindev/crossings/internal/pipeline"
	"github.com/nazanindev/crossings/internal/server"
)

func main() {
	var (
		addr      = flag.String("addr", ":8080", "listen address")
		webDir    = flag.String("web", "web", "directory of static web assets")
		source    = flag.String("source", "demo", "feed source: demo | live")
		interval  = flag.Duration("interval", 20*time.Second, "live poll interval (per feed)")
		wsfKey    = flag.String("wsf-key", os.Getenv("WSF_ACCESS_CODE"), "WSDOT ferries API access code (or $WSF_ACCESS_CODE)")
		openskyID = flag.String("opensky-user", os.Getenv("OPENSKY_USER"), "optional OpenSky username (raises rate limit)")
		openskyPw = flag.String("opensky-pass", os.Getenv("OPENSKY_PASS"), "optional OpenSky password")
	)
	flag.Parse()

	feeds := buildFeeds(*source, *interval, *wsfKey, *openskyID, *openskyPw)
	if len(feeds) == 0 {
		log.Fatal("no feeds configured")
	}

	// TTL 90s: a plane polled every 20s survives a couple of missed frames; a
	// docked ferry lingers briefly then fades. Broadcast every second so the
	// demo feed animates smoothly.
	pipe := pipeline.New(model.PugetSound, 90*time.Second, time.Second)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go pipe.Run(ctx, feeds)

	srv := &http.Server{
		Addr:    *addr,
		Handler: server.LogRequests(server.New(pipe, *webDir).Handler()),
	}

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	log.Printf("crossings: source=%s listening on http://localhost%s", *source, *addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server: %v", err)
	}
	log.Println("crossings: stopped")
}

// buildFeeds picks the feed set for the chosen source. In live mode OpenSky
// always runs (it works anonymously); WSF joins if a key is present, otherwise
// we fall back to the demo ferries so the water isn't empty.
func buildFeeds(source string, interval time.Duration, wsfKey, oskUser, oskPass string) []feed.Feed {
	switch source {
	case "demo":
		return []feed.Feed{&feed.Demo{}}

	case "live":
		feeds := []feed.Feed{
			&feed.OpenSky{
				BBox:     model.PugetSound,
				Interval: interval,
				User:     oskUser,
				Pass:     oskPass,
			},
		}
		if wsfKey != "" {
			feeds = append(feeds, &feed.WSF{AccessCode: wsfKey, Interval: interval})
		} else {
			log.Println("crossings: no WSF access code — using demo ferries (set -wsf-key for real ones)")
			feeds = append(feeds, &feed.Demo{NoPlanes: true})
		}
		return feeds

	default:
		log.Fatalf("unknown -source %q (want demo | live)", source)
		return nil
	}
}
