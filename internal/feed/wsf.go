package feed

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"time"

	"github.com/nazanindev/crossings/internal/model"
)

// WSF polls the WSDOT Washington State Ferries "vessel locations" API. Unlike
// generic AIS, this returns the actual named state ferries with their current
// route, so it's the cleanest ferry source for Puget Sound. It needs a free
// access code: https://wsdot.wa.gov/traffic/api/
//
// API: https://www.wsdot.wa.gov/ferries/api/vessels/documentation/rest.html
type WSF struct {
	AccessCode string
	Interval   time.Duration
	Client     *http.Client
}

func (f *WSF) Name() string { return "wsf" }

func (f *WSF) Run(ctx context.Context, out chan<- model.Vehicle) {
	if f.Interval <= 0 {
		f.Interval = 15 * time.Second
	}
	if f.Client == nil {
		f.Client = &http.Client{Timeout: 15 * time.Second}
	}

	t := time.NewTicker(f.Interval)
	defer t.Stop()

	f.poll(ctx, out)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f.poll(ctx, out)
		}
	}
}

// wsfVessel is the subset of the WSF response we use.
type wsfVessel struct {
	VesselID        int     `json:"VesselID"`
	VesselName      string  `json:"VesselName"`
	Latitude        float64 `json:"Latitude"`
	Longitude       float64 `json:"Longitude"`
	Speed           float64 `json:"Speed"`   // knots
	Heading         float64 `json:"Heading"` // degrees
	InService       bool    `json:"InService"`
	AtDock          bool    `json:"AtDock"`
	DepartingName   string  `json:"DepartingTerminalName"`
	ArrivingName    string  `json:"ArrivingTerminalName"`
}

func (f *WSF) poll(ctx context.Context, out chan<- model.Vehicle) {
	u := fmt.Sprintf(
		"https://www.wsdot.wa.gov/ferries/api/vessels/rest/vessellocations?apiaccesscode=%s",
		url.QueryEscape(f.AccessCode),
	)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return
	}

	resp, err := f.Client.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("wsf: request failed: %v", err)
		}
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		log.Printf("wsf: unexpected status %d (check WSF access code)", resp.StatusCode)
		return
	}

	var vessels []wsfVessel
	if err := json.NewDecoder(resp.Body).Decode(&vessels); err != nil {
		log.Printf("wsf: decode failed: %v", err)
		return
	}

	n := 0
	for _, v := range vessels {
		if !v.InService || v.Latitude == 0 || v.Longitude == 0 {
			continue
		}
		route := ""
		if v.DepartingName != "" && v.ArrivingName != "" {
			route = v.DepartingName + " → " + v.ArrivingName
		}
		send(ctx, out, model.Vehicle{
			ID:       fmt.Sprintf("wsf-%d", v.VesselID),
			Kind:     model.Ferry,
			Name:     v.VesselName,
			Lat:      v.Latitude,
			Lon:      v.Longitude,
			Heading:  v.Heading,
			SpeedKn:  v.Speed,
			Route:    route,
			OnGround: v.AtDock,
			Source:   "wsf",
			Updated:  time.Now(),
		})
		n++
	}
	if n > 0 {
		log.Printf("wsf: %d ferries in service", n)
	}
}
