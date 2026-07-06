// Package model defines the common schema that every feed normalizes into.
//
// Aircraft (ADS-B) and ferries (AIS/WSF) arrive in wildly different shapes;
// the whole point of the pipeline is that downstream code only ever sees a
// Vehicle. Nothing past the feed layer knows or cares where a point came from.
package model

import "time"

// Kind distinguishes the two things that move across the Sound.
type Kind string

const (
	Plane Kind = "plane"
	Ferry Kind = "ferry"
)

// Vehicle is one moving thing at one moment in time — the unit that flows
// through the pipeline and out to the browser.
type Vehicle struct {
	ID       string    `json:"id"`             // stable per-source id (icao24, vessel id)
	Kind     Kind      `json:"kind"`           // plane | ferry
	Name     string    `json:"name"`           // callsign or vessel name
	Lat      float64   `json:"lat"`            //
	Lon      float64   `json:"lon"`            //
	Heading  float64   `json:"heading"`        // degrees, 0 = north, clockwise
	SpeedKn  float64   `json:"speed"`          // knots
	AltFt    float64   `json:"alt,omitempty"`  // feet, planes only
	Route    string    `json:"route,omitempty"`// ferries only, "Seattle → Bainbridge"
	OnGround bool      `json:"onGround,omitempty"`
	Source   string    `json:"source"`         // feed name that produced this
	Updated  time.Time `json:"updated"`        // when the pipeline last saw it
}

// BBox is an axis-aligned geofence in lat/lon degrees.
type BBox struct {
	MinLat, MinLon, MaxLat, MaxLon float64
}

// Contains reports whether a point falls inside the box (inclusive).
func (b BBox) Contains(lat, lon float64) bool {
	return lat >= b.MinLat && lat <= b.MaxLat &&
		lon >= b.MinLon && lon <= b.MaxLon
}

// PugetSound is the region the pipeline keeps. Everything outside is dropped
// at ingest, so both the OpenSky query and the geofence agree on one frame:
// SeaTac's airspace down to the ferry lanes of the central Sound.
var PugetSound = BBox{
	MinLat: 47.0, MinLon: -123.3,
	MaxLat: 48.5, MaxLon: -122.0,
}
