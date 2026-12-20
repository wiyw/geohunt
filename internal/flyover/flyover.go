// Package flyover locates a recording from the Doppler curves of aircraft in
// its background, matched against ADS-B tracks.
//
// The measured curve gives the aircraft's speed, its closest-approach slant
// distance and the moment it passed. For every candidate ground position the
// aircraft's real track says what slant distance would have been heard, so
// positions that reproduce the measurement are voted for. Two flyovers from
// different directions intersect their rings; the silence between them
// rejects points near other aircraft.
package flyover

import (
	"context"
	"math"
	"sort"
	"time"

	"github.com/wiyw/geohunt/internal/adsb"
	"github.com/wiyw/geohunt/internal/ingest"
)

// SpeedOfSound in m/s at 20 C.
const SpeedOfSound = 343.0

// Event is one measured flyover.
type Event struct {
	Time          time.Time `json:"time"`
	SlantDistance float64   `json:"slant_distance_m"`
	Speed         float64   `json:"speed_mps"`
	Confidence    float64   `json:"confidence"`
	SegmentStart  float64   `json:"segment_start_s"`
}

// MeasureOptions tunes audio measurement.
type MeasureOptions struct {
	RecordingStart  time.Time // absolute time of the recording's first sample
	Band            ingest.ToneBand
	MaxGapSeconds   float64 // split flyovers when the tone track is silent this long
	MinPoints       int
	MaxAudioSeconds int // 0 = the whole recording (default one hour)
}

// Measure extracts the audio, tracks tonal curves and fits a flyover to each
// segment. It returns the events and the raw tone track.
func Measure(ctx context.Context, mediaPath string, opts MeasureOptions) ([]Event, []ingest.TonePoint, error) {
	if opts.MaxAudioSeconds == 0 {
		opts.MaxAudioSeconds = 3600
	}
	samples, rate, err := ingest.ExtractAudioSamplesWindow(ctx, mediaPath, opts.MaxAudioSeconds)
	if err != nil {
		return nil, nil, err
	}
	if opts.Band.MinHz == 0 && opts.Band.MaxHz == 0 {
		opts.Band = ingest.ToneBand{MinHz: 60, MaxHz: 600}
	}
	if opts.MaxGapSeconds <= 0 {
		opts.MaxGapSeconds = 20
	}
	if opts.MinPoints <= 0 {
		opts.MinPoints = 12
	}
	points := ingest.TrackTonesInBand(samples, rate, opts.Band)
	var events []Event
	for _, segment := range Segment(points, opts.MaxGapSeconds) {
		if len(segment) < opts.MinPoints {
			continue
		}
		estimate, ok := ingest.EstimateDoppler(segment)
		if !ok || estimate.ClosestApproachMeters <= 0 {
			continue
		}
		event := Event{
			SlantDistance: estimate.ClosestApproachMeters,
			Speed:         estimate.SpeedMps,
			Confidence:    estimate.Confidence,
			SegmentStart:  segment[0].Time,
		}
		if !opts.RecordingStart.IsZero() {
			event.Time = opts.RecordingStart.Add(time.Duration(estimate.CPATime * float64(time.Second)))
		}
		events = append(events, event)
	}
	sort.Slice(events, func(i, j int) bool { return events[i].SegmentStart < events[j].SegmentStart })
	return events, points, nil
}

// Segment splits a tone track wherever it goes quiet for longer than maxGap.
func Segment(points []ingest.TonePoint, maxGap float64) [][]ingest.TonePoint {
	if maxGap <= 0 {
		maxGap = 20
	}
	var out [][]ingest.TonePoint
	var current []ingest.TonePoint
	for _, point := range points {
		if len(current) > 0 && point.Time-current[len(current)-1].Time > maxGap {
			out = append(out, current)
			current = nil
		}
		current = append(current, point)
	}
	if len(current) > 0 {
		out = append(out, current)
	}
	return out
}

// Bounds is a latitude/longitude search box.
type Bounds struct {
	MinLat float64
	MinLon float64
	MaxLat float64
	MaxLon float64
}

// Valid reports whether the box has area.
func (b Bounds) Valid() bool {
	return b.MaxLat > b.MinLat && b.MaxLon > b.MinLon
}

// Contains reports whether the coordinate is inside the box.
func (b Bounds) Contains(lat, lon float64) bool {
	return lat >= b.MinLat && lat <= b.MaxLat && lon >= b.MinLon && lon <= b.MaxLon
}

// Options tunes the search.
type Options struct {
	Bounds          Bounds
	GridMeters      float64
	MaxSlantMeters  float64
	SilenceRadiusM  float64
	RecordingWindow time.Duration
	Refine          bool
}

// Candidate is one ranked ground position.
type Candidate struct {
	Lat           float64  `json:"lat"`
	Lng           float64  `json:"lng"`
	Score         float64  `json:"score"`
	Events        int      `json:"events"`
	Flights       []string `json:"flights"`
	DistanceError float64  `json:"distance_error_m"`
}

// Result is the whole search output.
type Result struct {
	Candidates []Candidate `json:"candidates"`
	Flights    int         `json:"flights"`
	GridPoints int         `json:"grid_points"`
	Events     int         `json:"events"`
	Notes      []string    `json:"notes"`
}

// Search scores every grid position in the box against the measured events.
func Search(tracks []adsb.Track, events []Event, opts Options) Result {
	result := Result{Flights: len(tracks)}
	if opts.GridMeters <= 0 {
		opts.GridMeters = 200
	}
	if opts.MaxSlantMeters <= 0 {
		opts.MaxSlantMeters = 30000
	}
	if opts.SilenceRadiusM <= 0 {
		opts.SilenceRadiusM = 2500
	}
	if opts.RecordingWindow <= 0 {
		opts.RecordingWindow = 20 * time.Minute
	}

	var usable []Event
	for _, event := range events {
		if event.Time.IsZero() || event.SlantDistance <= 0 || event.SlantDistance > opts.MaxSlantMeters {
			continue
		}
		usable = append(usable, event)
	}
	result.Events = len(usable)
	if len(usable) == 0 {
		result.Notes = append(result.Notes,
			"no usable Doppler event: a measured CPA distance and a known recording time are required (--time)")
		return result
	}
	if !opts.Bounds.Valid() {
		minLat, minLon, maxLat, maxLon, ok := adsb.TrackBounds(tracks)
		if !ok {
			result.Notes = append(result.Notes, "the ADS-B data contains no positions")
			return result
		}
		const pad = 0.05
		opts.Bounds = Bounds{MinLat: minLat - pad, MinLon: minLon - pad, MaxLat: maxLat + pad, MaxLon: maxLon + pad}
	}

	latStep := opts.GridMeters / 111320.0
	midLat := (opts.Bounds.MinLat + opts.Bounds.MaxLat) / 2
	cosLat := math.Cos(midLat * math.Pi / 180)
	if cosLat < 0.05 {
		cosLat = 0.05
	}
	lonStep := opts.GridMeters / (111320.0 * cosLat)
	nLat := int(math.Floor((opts.Bounds.MaxLat-opts.Bounds.MinLat)/latStep)) + 1
	nLon := int(math.Floor((opts.Bounds.MaxLon-opts.Bounds.MinLon)/lonStep)) + 1
	for nLat*nLon > 4_000_000 {
		latStep *= 2
		lonStep *= 2
		nLat = int(math.Floor((opts.Bounds.MaxLat-opts.Bounds.MinLat)/latStep)) + 1
		nLon = int(math.Floor((opts.Bounds.MaxLon-opts.Bounds.MinLon)/lonStep)) + 1
	}
	result.GridPoints = nLat * nLon

	type cell struct {
		lat, lon float64
		weights  []float64
		flights  []string
		errs     []float64
	}
	cells := map[[2]int]*cell{}

	for eventIndex, event := range usable {
		emitTime := event.Time.Add(-time.Duration(event.SlantDistance / SpeedOfSound * float64(time.Second)))
		for _, track := range tracks {
			position, ok := track.At(emitTime)
			if !ok {
				continue
			}
			alt := math.Max(0, position.AltM)
			if alt >= event.SlantDistance {
				continue
			}
			ring := math.Sqrt(event.SlantDistance*event.SlantDistance - alt*alt)
			tolerance := math.Max(opts.GridMeters*2, ring*0.08)
			latRange := (ring + tolerance) / 111320
			lonRange := (ring + tolerance) / (111320 * cosLat)
			i0 := int(math.Floor((position.Lat - latRange - opts.Bounds.MinLat) / latStep))
			i1 := int(math.Ceil((position.Lat + latRange - opts.Bounds.MinLat) / latStep))
			j0 := int(math.Floor((position.Lon - lonRange - opts.Bounds.MinLon) / lonStep))
			j1 := int(math.Ceil((position.Lon + lonRange - opts.Bounds.MinLon) / lonStep))
			for i := max(0, i0); i <= min(nLat-1, i1); i++ {
				lat := opts.Bounds.MinLat + float64(i)*latStep
				for j := max(0, j0); j <= min(nLon-1, j1); j++ {
					lon := opts.Bounds.MinLon + float64(j)*lonStep
					horizontal := DistanceMeters(position.Lat, position.Lon, lat, lon)
					err := math.Abs(horizontal - ring)
					if err > tolerance {
						continue
					}
					weight := 1 - err/tolerance
					key := [2]int{i, j}
					c := cells[key]
					if c == nil {
						c = &cell{
							lat: lat, lon: lon,
							weights: make([]float64, len(usable)),
							flights: make([]string, len(usable)),
							errs:    make([]float64, len(usable)),
						}
						cells[key] = c
					}
					if weight > c.weights[eventIndex] {
						c.weights[eventIndex] = weight
						c.flights[eventIndex] = track.ID
						c.errs[eventIndex] = err
					}
				}
			}
		}
	}

	type ranked struct {
		lat, lon    float64
		score       float64
		matched     int
		flights     []string
		distanceErr float64
	}
	rankedCells := make([]ranked, 0, len(cells))
	for _, c := range cells {
		score := 0.0
		matched := 0
		var flights []string
		distanceErr := 0.0
		for eventIndex := range usable {
			if c.weights[eventIndex] > 0 {
				score += c.weights[eventIndex]
				matched++
				flights = append(flights, c.flights[eventIndex])
				distanceErr += c.errs[eventIndex]
			}
		}
		if matched == 0 {
			continue
		}
		if matched < len(usable) {
			score *= 0.5
		}
		rankedCells = append(rankedCells, ranked{
			lat: c.lat, lon: c.lon, score: score, matched: matched,
			flights: flights, distanceErr: distanceErr,
		})
	}
	sort.Slice(rankedCells, func(i, j int) bool { return rankedCells[i].score > rankedCells[j].score })

	// Silence constraint: a point where some other aircraft passed close
	// while the recording was quiet is less likely.
	windowStart := usable[0].Time
	windowEnd := usable[len(usable)-1].Time
	if opts.RecordingWindow > windowEnd.Sub(windowStart) {
		windowEnd = windowStart.Add(opts.RecordingWindow)
	}
	for i := range rankedCells {
		if i >= 60 {
			break
		}
		penalties := 0
		for _, track := range tracks {
			if containsString(rankedCells[i].flights, track.ID) {
				continue
			}
			if trackWithin(rankedCells[i].lat, rankedCells[i].lon, track, windowStart, windowEnd, opts.SilenceRadiusM) {
				penalties++
			}
		}
		if penalties > 0 {
			rankedCells[i].score -= 0.12 * float64(penalties)
		}
	}
	sort.Slice(rankedCells, func(i, j int) bool { return rankedCells[i].score > rankedCells[j].score })

	if opts.Refine && len(rankedCells) > 0 {
		refined := make([]ranked, 0, 6)
		for i := 0; i < len(rankedCells) && i < 6; i++ {
			best := rankedCells[i]
			for di := -2; di <= 2; di++ {
				for dj := -2; dj <= 2; dj++ {
					lat := rankedCells[i].lat + float64(di)*opts.GridMeters/4/111320
					lon := rankedCells[i].lon + float64(dj)*opts.GridMeters/4/(111320*cosLat)
					if !opts.Bounds.Contains(lat, lon) {
						continue
					}
					score, matched, flights, distanceErr := scoreAt(lat, lon, usable, tracks, opts.GridMeters)
					if score > best.score {
						best = ranked{lat: lat, lon: lon, score: score, matched: matched, flights: flights, distanceErr: distanceErr}
					}
				}
			}
			refined = append(refined, best)
		}
		rankedCells = refined
		sort.Slice(rankedCells, func(i, j int) bool { return rankedCells[i].score > rankedCells[j].score })
	}

	for _, c := range rankedCells {
		if len(result.Candidates) >= 10 {
			break
		}
		duplicate := false
		for _, kept := range result.Candidates {
			if DistanceMeters(c.lat, c.lon, kept.Lat, kept.Lng) < opts.GridMeters {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		result.Candidates = append(result.Candidates, Candidate{
			Lat: c.lat, Lng: c.lon, Score: c.score, Events: c.matched,
			Flights: c.flights, DistanceError: c.distanceErr,
		})
	}

	if len(usable) == 1 {
		result.Notes = append(result.Notes,
			"one flyover gives a ring around the aircraft position, not a point: add a second flyover from another direction")
	}
	if len(result.Candidates) == 0 {
		result.Notes = append(result.Notes,
			"no ADS-B track matched these events in the search area; check the recording time, the archive's day, or widen --bbox")
	}
	result.Notes = append(result.Notes,
		"slant distances assume a flat ground plane (no terrain elevation yet), so expect a few hundred metres of bias in hilly areas")
	return result
}

func scoreAt(lat, lon float64, events []Event, tracks []adsb.Track, grid float64) (float64, int, []string, float64) {
	score := 0.0
	matched := 0
	var flights []string
	distanceErr := 0.0
	for _, event := range events {
		emitTime := event.Time.Add(-time.Duration(event.SlantDistance / SpeedOfSound * float64(time.Second)))
		bestWeight := 0.0
		bestFlight := ""
		bestErr := 0.0
		for _, track := range tracks {
			position, ok := track.At(emitTime)
			if !ok {
				continue
			}
			alt := math.Max(0, position.AltM)
			if alt >= event.SlantDistance {
				continue
			}
			ring := math.Sqrt(event.SlantDistance*event.SlantDistance - alt*alt)
			tolerance := math.Max(grid*2, ring*0.08)
			err := math.Abs(DistanceMeters(lat, lon, position.Lat, position.Lon) - ring)
			if err > tolerance {
				continue
			}
			weight := 1 - err/tolerance
			if weight > bestWeight {
				bestWeight = weight
				bestFlight = track.ID
				bestErr = err
			}
		}
		if bestWeight > 0 {
			score += bestWeight
			matched++
			flights = append(flights, bestFlight)
			distanceErr += bestErr
		}
	}
	if matched < len(events) && len(events) > 0 {
		score *= 0.5
	}
	return score, matched, flights, distanceErr
}

func trackWithin(lat, lon float64, track adsb.Track, start, end time.Time, radius float64) bool {
	cosLat := math.Cos(lat * math.Pi / 180)
	radiusSq := radius * radius
	for _, point := range track.Points {
		if point.Time.Before(start) || point.Time.After(end) {
			continue
		}
		dLon := (point.Lon - lon) * 111320 * cosLat
		dLat := (point.Lat - lat) * 111320
		alt := point.AltM
		if dLat*dLat+dLon*dLon+alt*alt < radiusSq {
			return true
		}
	}
	return false
}

func containsString(values []string, needle string) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}

// DistanceMeters is the haversine distance between two coordinates.
func DistanceMeters(lat1, lon1, lat2, lon2 float64) float64 {
	const earthRadius = 6371000.0
	rad := math.Pi / 180
	dLat := (lat2 - lat1) * rad
	dLon := (lon2 - lon1) * rad
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dLon/2)*math.Sin(dLon/2)
	return 2 * earthRadius * math.Asin(math.Min(1, math.Sqrt(a)))
}
