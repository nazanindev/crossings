package feed

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/nazanindev/crossings/internal/model"
)

// OpenSky polls the OpenSky Network REST API for aircraft state vectors inside
// a bounding box. Anonymous access works with no credentials (at a lower rate
// limit); optional basic-auth credentials raise it. A bounding-box query is
// cheap, so a 15–30s interval sits comfortably within the free tier.
//
// API: https://openskynetwork.github.io/opensky-api/rest.html
type OpenSky struct {
	BBox     model.BBox
	Interval time.Duration
	Client   *http.Client
	User     string // optional
	Pass     string // optional
}

func (f *OpenSky) Name() string { return "opensky" }

func (f *OpenSky) Run(ctx context.Context, out chan<- model.Vehicle) {
	if f.Interval <= 0 {
		f.Interval = 20 * time.Second
	}
	if f.Client == nil {
		f.Client = &http.Client{Timeout: 15 * time.Second}
	}

	t := time.NewTicker(f.Interval)
	defer t.Stop()

	f.poll(ctx, out) // fire once immediately so the map isn't empty on boot
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f.poll(ctx, out)
		}
	}
}

// statesResponse mirrors /states/all. Each state is a heterogeneous array,
// which is why we decode into []any and index it defensively below.
type statesResponse struct {
	Time   int64   `json:"time"`
	States [][]any `json:"states"`
}

func (f *OpenSky) poll(ctx context.Context, out chan<- model.Vehicle) {
	b := f.BBox
	url := fmt.Sprintf(
		"https://opensky-network.org/api/states/all?lamin=%f&lomin=%f&lamax=%f&lomax=%f",
		b.MinLat, b.MinLon, b.MaxLat, b.MaxLon,
	)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return
	}
	if f.User != "" {
		req.SetBasicAuth(f.User, f.Pass)
	}

	resp, err := f.Client.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("opensky: request failed: %v", err)
		}
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests {
		log.Printf("opensky: rate limited (429) — back off with a longer -interval or add credentials")
		return
	}
	if resp.StatusCode != http.StatusOK {
		log.Printf("opensky: unexpected status %d", resp.StatusCode)
		return
	}

	var data statesResponse
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		log.Printf("opensky: decode failed: %v", err)
		return
	}

	seen := time.Unix(data.Time, 0)
	n := 0
	for _, s := range data.States {
		v, ok := f.parseState(s, seen)
		if !ok {
			continue
		}
		send(ctx, out, v)
		n++
	}
	if n > 0 {
		log.Printf("opensky: %d aircraft in frame", n)
	}
}

// State-vector indices, per the OpenSky REST docs.
const (
	sICAO24    = 0
	sCallsign  = 1
	sLongitude = 5
	sLatitude  = 6
	sBaroAlt   = 7
	sOnGround  = 8
	sVelocity  = 9  // m/s
	sTrueTrack = 10 // heading, degrees
	sGeoAlt    = 13
)

func (f *OpenSky) parseState(s []any, seen time.Time) (model.Vehicle, bool) {
	lat, okLat := asFloat(s, sLatitude)
	lon, okLon := asFloat(s, sLongitude)
	if !okLat || !okLon {
		return model.Vehicle{}, false
	}

	id, _ := asString(s, sICAO24)
	if id == "" {
		return model.Vehicle{}, false
	}

	name := strings.TrimSpace(func() string { v, _ := asString(s, sCallsign); return v }())
	if name == "" {
		name = strings.ToUpper(id)
	}

	heading, _ := asFloat(s, sTrueTrack)
	velMS, _ := asFloat(s, sVelocity)
	onGround, _ := asBool(s, sOnGround)

	// Prefer geometric altitude; fall back to barometric.
	altM, ok := asFloat(s, sGeoAlt)
	if !ok {
		altM, _ = asFloat(s, sBaroAlt)
	}

	return model.Vehicle{
		ID:       id,
		Kind:     model.Plane,
		Name:     name,
		Lat:      lat,
		Lon:      lon,
		Heading:  heading,
		SpeedKn:  velMS * 1.94384, // m/s → knots
		AltFt:    altM * 3.28084,  // m → feet
		OnGround: onGround,
		Source:   "opensky",
		Updated:  seen,
	}, true
}

// asFloat / asString / asBool read a JSON value out of a heterogeneous array,
// treating null / missing / wrong-type entries as "absent".
func asFloat(s []any, i int) (float64, bool) {
	if i >= len(s) {
		return 0, false
	}
	v, ok := s[i].(float64)
	return v, ok
}

func asString(s []any, i int) (string, bool) {
	if i >= len(s) {
		return "", false
	}
	v, ok := s[i].(string)
	return v, ok
}

func asBool(s []any, i int) (bool, bool) {
	if i >= len(s) {
		return false, false
	}
	v, ok := s[i].(bool)
	return v, ok
}
