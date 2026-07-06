// Package feed holds the sources that push vehicle positions into the pipeline.
//
// Every source implements Feed. The pipeline runs each one in its own
// goroutine and fans their output into a single channel, so adding a new
// source (a second AIS provider, a webcam scraper, whatever) is just another
// Feed — nothing downstream changes.
package feed

import (
	"context"

	"github.com/nazanindev/crossings/internal/model"
)

// Feed is a source of vehicle updates.
//
// Run blocks until ctx is cancelled, emitting Vehicles on out as they arrive.
// It must never close out (the pipeline owns it) and must return promptly once
// ctx is done. Sends should respect ctx so a slow consumer can't wedge shutdown.
type Feed interface {
	// Name is a short, stable identifier used for status and the Source field.
	Name() string
	// Run drives the source until ctx is cancelled.
	Run(ctx context.Context, out chan<- model.Vehicle)
}

// send is a small helper: emit v unless ctx is already done. Feeds use this so
// they never block forever on a channel during shutdown.
func send(ctx context.Context, out chan<- model.Vehicle, v model.Vehicle) {
	select {
	case out <- v:
	case <-ctx.Done():
	}
}
