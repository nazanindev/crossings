package feed

import (
	"context"
	"math"
	"time"

	"github.com/nazanindev/crossings/internal/model"
)

// Demo is a synthetic feed: no network, no keys, runs anywhere. It animates a
// handful of real Washington State Ferry runs (vessels sliding back and forth
// across their actual routes) and aircraft transiting SeaTac's airspace. It
// exists so the map looks alive the instant you `go run` it — and so the rest
// of the pipeline has something to chew on offline.
type Demo struct {
	Interval time.Duration
	// NoPlanes emits only the synthetic ferries — used as the ferry fallback in
	// live mode, where real aircraft come from OpenSky.
	NoPlanes bool
}

func (f *Demo) Name() string { return "demo" }

// point is a lat/lon terminal or waypoint.
type point struct{ lat, lon float64 }

// ferryRun is one vessel shuttling between two terminals.
type ferryRun struct {
	name   string
	a, b   point
	route  string
	period time.Duration // one full A→B→A round trip
	phase  float64       // 0..1 starting offset, so they don't move in lockstep
}

// planeRun is one aircraft crossing the frame along a straight track.
type planeRun struct {
	callsign string
	from, to point
	period   time.Duration
	phase    float64
	altFt    float64
	speedKn  float64
}

// Real WSF terminals (approximate dock coordinates).
var (
	seattle      = point{47.6034, -122.3384}
	bainbridge   = point{47.6231, -122.5112}
	bremerton    = point{47.5644, -122.6270}
	edmonds      = point{47.8134, -122.3823}
	kingston     = point{47.7959, -122.4968}
	mukilteo     = point{47.9493, -122.3045}
	clinton      = point{47.9754, -122.3516}
	fauntleroy   = point{47.5233, -122.3925}
	vashon       = point{47.5083, -122.4644}
	pointDefiance = point{47.3057, -122.5145}
	tahlequah    = point{47.3339, -122.5079}
)

var demoFerries = []ferryRun{
	{"Wenatchee", seattle, bainbridge, "Seattle ⇄ Bainbridge Island", 70 * time.Minute, 0.10},
	{"Kaleetan", seattle, bremerton, "Seattle ⇄ Bremerton", 120 * time.Minute, 0.55},
	{"Spokane", edmonds, kingston, "Edmonds ⇄ Kingston", 60 * time.Minute, 0.30},
	{"Tokitae", mukilteo, clinton, "Mukilteo ⇄ Clinton", 40 * time.Minute, 0.72},
	{"Issaquah", fauntleroy, vashon, "Fauntleroy ⇄ Vashon", 35 * time.Minute, 0.05},
	{"Chetzemoka", pointDefiance, tahlequah, "Point Defiance ⇄ Tahlequah", 30 * time.Minute, 0.42},
}

// A few aircraft: approaches and departures around SeaTac (47.45, -122.31)
// plus high transits. Tracks are straight lines across the geofence.
var demoPlanes = []planeRun{
	{"ASA412", point{48.4, -122.25}, point{47.30, -122.35}, 14 * time.Minute, 0.00, 12000, 320}, // south approach
	{"DAL1885", point{47.20, -122.20}, point{48.45, -122.55}, 16 * time.Minute, 0.35, 31000, 440}, // north departure
	{"UAL602", point{47.45, -121.95}, point{47.55, -123.25}, 18 * time.Minute, 0.60, 34000, 460}, // west transit
	{"ASA77", point{48.30, -123.10}, point{47.10, -122.10}, 15 * time.Minute, 0.20, 9000, 280}, // SE approach
	{"QXE2410", point{47.35, -122.55}, point{48.20, -122.10}, 20 * time.Minute, 0.80, 27000, 400},
	{"SKW3301", point{48.10, -122.05}, point{47.15, -123.20}, 17 * time.Minute, 0.50, 22000, 380},
	{"ASA1290", point{47.15, -122.90}, point{48.40, -122.30}, 19 * time.Minute, 0.12, 18000, 360},
	{"FDX1220", point{47.60, -123.28}, point{47.40, -121.98}, 22 * time.Minute, 0.68, 36000, 470},
}

func (f *Demo) Run(ctx context.Context, out chan<- model.Vehicle) {
	if f.Interval <= 0 {
		f.Interval = time.Second
	}
	t := time.NewTicker(f.Interval)
	defer t.Stop()

	emit := func() {
		now := time.Now()
		for _, fr := range demoFerries {
			send(ctx, out, fr.at(now))
		}
		if !f.NoPlanes {
			for _, pl := range demoPlanes {
				send(ctx, out, pl.at(now))
			}
		}
	}

	emit()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			emit()
		}
	}
}

// at computes the ferry's position now. It rides a triangle wave from A to B
// and back; speed eases to near-zero at each dock and peaks mid-channel.
func (fr ferryRun) at(now time.Time) model.Vehicle {
	u := cycle(now, fr.period, fr.phase) // 0..1 across the full round trip
	tri, forward := triangle(u)          // 0..1 along A→B, plus direction

	lat := lerp(fr.a.lat, fr.b.lat, tri)
	lon := lerp(fr.a.lon, fr.b.lon, tri)

	var hdg float64
	if forward {
		hdg = bearing(fr.a, fr.b)
	} else {
		hdg = bearing(fr.b, fr.a)
	}

	// Slow at the docks (tri near 0 or 1), ~17kn mid-crossing.
	speed := 17 * math.Sin(math.Pi*tri)
	atDock := speed < 1.5

	return model.Vehicle{
		ID:       "demo-ferry-" + fr.name,
		Kind:     model.Ferry,
		Name:     fr.name,
		Lat:      lat,
		Lon:      lon,
		Heading:  hdg,
		SpeedKn:  math.Round(speed*10) / 10,
		Route:    fr.route,
		OnGround: atDock,
		Source:   "demo",
		Updated:  now,
	}
}

// at computes the plane's position now, sliding from → to and looping. A gentle
// sine on altitude reads as a climb/descent rather than a dead-level track.
func (pl planeRun) at(now time.Time) model.Vehicle {
	u := cycle(now, pl.period, pl.phase)
	lat := lerp(pl.from.lat, pl.to.lat, u)
	lon := lerp(pl.from.lon, pl.to.lon, u)
	alt := pl.altFt * (0.9 + 0.1*math.Sin(2*math.Pi*u))

	return model.Vehicle{
		ID:      "demo-plane-" + pl.callsign,
		Kind:    model.Plane,
		Name:    pl.callsign,
		Lat:     lat,
		Lon:     lon,
		Heading: bearing(pl.from, pl.to),
		SpeedKn: pl.speedKn,
		AltFt:   math.Round(alt),
		Source:  "demo",
		Updated: now,
	}
}

// cycle returns the fraction [0,1) through one period, offset by phase.
func cycle(now time.Time, period time.Duration, phase float64) float64 {
	if period <= 0 {
		return 0
	}
	secs := float64(now.UnixNano()) / 1e9
	p := secs/period.Seconds() + phase
	return p - math.Floor(p)
}

// triangle maps u in [0,1) to a 0→1→0 ramp, and reports whether we're on the
// rising (forward, A→B) half.
func triangle(u float64) (val float64, forward bool) {
	if u < 0.5 {
		return u * 2, true
	}
	return 2 - u*2, false
}

func lerp(a, b, t float64) float64 { return a + (b-a)*t }

// bearing is the initial great-circle heading from p1 to p2, in degrees.
func bearing(p1, p2 point) float64 {
	φ1 := rad(p1.lat)
	φ2 := rad(p2.lat)
	Δλ := rad(p2.lon - p1.lon)
	y := math.Sin(Δλ) * math.Cos(φ2)
	x := math.Cos(φ1)*math.Sin(φ2) - math.Sin(φ1)*math.Cos(φ2)*math.Cos(Δλ)
	return math.Mod(deg(math.Atan2(y, x))+360, 360)
}

func rad(d float64) float64 { return d * math.Pi / 180 }
func deg(r float64) float64 { return r * 180 / math.Pi }
