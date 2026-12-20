package solvers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Tachyon is a client for a local Tachyon geocoder
// (https://github.com/marselnenaj/tachyon), which serves a Photon-compatible
// API on 127.0.0.1:8789.
type Tachyon struct {
	Base string
	HTTP *http.Client
}

// TachyonPlace is one geocoding hit.
type TachyonPlace struct {
	Name        string
	Country     string
	CountryCode string
	City        string
	State       string
	Street      string
	HouseNumber string
	Postcode    string
	Kind        string
	Lat         float64
	Lng         float64
}

// Label is a readable name for the place.
func (p TachyonPlace) Label() string {
	if p.Name != "" {
		return p.Name
	}
	parts := []string{}
	for _, part := range []string{p.Street, p.City, p.State, p.Country} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, ", ")
}

// NewTachyon points at the default local Tachyon instance.
func NewTachyon() *Tachyon {
	return &Tachyon{
		Base: "http://127.0.0.1:8789",
		HTTP: &http.Client{Timeout: 8 * time.Second},
	}
}

// Available checks whether Tachyon answers locally.
func (t *Tachyon) Available(ctx context.Context) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.Base+"/health", nil)
	if err != nil {
		return false
	}
	resp, err := t.HTTP.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	// 503 while shards warm up: the server is there and can still answer.
	return resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusServiceUnavailable
}

// Reverse names a coordinate.
func (t *Tachyon) Reverse(ctx context.Context, lat, lng float64) (TachyonPlace, error) {
	q := url.Values{}
	q.Set("lat", strconv.FormatFloat(lat, 'f', 6, 64))
	q.Set("lon", strconv.FormatFloat(lng, 'f', 6, 64))
	q.Set("limit", "1")
	q.Set("lang", "en")
	places, err := t.fetch(ctx, "/reverse?"+q.Encode())
	if err != nil {
		return TachyonPlace{}, err
	}
	if len(places) == 0 {
		return TachyonPlace{}, fmt.Errorf("tachyon found no place at %.5f, %.5f", lat, lng)
	}
	return places[0], nil
}

// Search geocodes a text query, biased towards lat/lng when given.
func (t *Tachyon) Search(ctx context.Context, query string, lat, lng float64, limit int) ([]TachyonPlace, error) {
	q := url.Values{}
	q.Set("q", query)
	q.Set("limit", strconv.Itoa(limit))
	q.Set("lang", "en")
	if lat != 0 || lng != 0 {
		q.Set("lat", strconv.FormatFloat(lat, 'f', 6, 64))
		q.Set("lon", strconv.FormatFloat(lng, 'f', 6, 64))
	}
	return t.fetch(ctx, "/api?"+q.Encode())
}

type photonFeatureCollection struct {
	Features []struct {
		Geometry struct {
			Coordinates []float64 `json:"coordinates"`
		} `json:"geometry"`
		Properties struct {
			Name        string `json:"name"`
			Country     string `json:"country"`
			CountryCode string `json:"countrycode"`
			City        string `json:"city"`
			State       string `json:"state"`
			Street      string `json:"street"`
			HouseNumber string `json:"housenumber"`
			Postcode    string `json:"postcode"`
			OSMKey      string `json:"osm_key"`
			OSMValue    string `json:"osm_value"`
			Type        string `json:"type"`
		} `json:"properties"`
	} `json:"features"`
}

func (t *Tachyon) fetch(ctx context.Context, path string) ([]TachyonPlace, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.Base+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := t.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusServiceUnavailable {
		return nil, fmt.Errorf("tachyon is warming up (503); try again in a moment")
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("tachyon: %s", resp.Status)
	}
	var payload photonFeatureCollection
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&payload); err != nil {
		return nil, err
	}
	places := make([]TachyonPlace, 0, len(payload.Features))
	for _, feature := range payload.Features {
		if len(feature.Geometry.Coordinates) < 2 {
			continue
		}
		props := feature.Properties
		kind := props.Type
		if props.OSMKey != "" {
			kind = props.OSMKey + "=" + props.OSMValue
		}
		places = append(places, TachyonPlace{
			Name:        props.Name,
			Country:     props.Country,
			CountryCode: strings.ToUpper(props.CountryCode),
			City:        props.City,
			State:       props.State,
			Street:      props.Street,
			HouseNumber: props.HouseNumber,
			Postcode:    props.Postcode,
			Kind:        kind,
			Lat:         feature.Geometry.Coordinates[1],
			Lng:         feature.Geometry.Coordinates[0],
		})
	}
	return places, nil
}

// TachyonCandidates converts search hits into ranked candidates.
func TachyonCandidates(ctx context.Context, t *Tachyon, queries []string, biasLat, biasLng float64) []Candidate {
	var out []Candidate
	for _, query := range queries {
		places, err := t.Search(ctx, query, biasLat, biasLng, 3)
		if err != nil {
			continue
		}
		for _, place := range places {
			if place.Lat == 0 && place.Lng == 0 {
				continue
			}
			confidence := 0.50
			switch {
			case strings.HasPrefix(place.Kind, "place"):
				confidence = 0.48
			case strings.HasPrefix(place.Kind, "highway"), strings.HasPrefix(place.Kind, "railway"):
				confidence = 0.55
			case strings.HasPrefix(place.Kind, "amenity"), strings.HasPrefix(place.Kind, "tourism"),
				strings.HasPrefix(place.Kind, "shop"), strings.HasPrefix(place.Kind, "building"):
				confidence = 0.58
			}
			out = append(out, Candidate{
				Source:       "tachyon",
				Name:         place.Label(),
				Country:      place.Country,
				Region:       firstNonEmpty(place.State, place.City),
				Lat:          place.Lat,
				Lng:          place.Lng,
				Confidence:   confidence,
				RadiusMeters: 150,
				Reasoning:    "Tachyon local geocoder match for " + strconv.Quote(query),
			})
		}
	}
	return out
}
