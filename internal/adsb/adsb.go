// Package adsb loads historical ADS-B tracks from local archives so the
// flyover solver can match measured aircraft Doppler events to real flights.
//
// Supported inputs: JSONL/NDJSON streams of aircraft records, tar1090 /
// dump1090 "aircraft.json" snapshots, OpenSky "/states/all" responses, generic
// {"tracks": ...} or {"points": ...} documents, and CSV with a header row.
package adsb

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Point is one aircraft position report.
type Point struct {
	Time        time.Time `json:"time"`
	Lat         float64   `json:"lat"`
	Lon         float64   `json:"lon"`
	AltM        float64   `json:"alt_m"`
	GroundSpeed float64   `json:"ground_speed,omitempty"` // m/s
	TrackDeg    float64   `json:"track_deg,omitempty"`
}

// Track is one aircraft's ordered positions.
type Track struct {
	ID       string  `json:"id"`
	Callsign string  `json:"callsign,omitempty"`
	TypeCode string  `json:"type_code,omitempty"`
	Points   []Point `json:"points"`
}

// LoadFiles loads and merges several archives.
func LoadFiles(paths []string) ([]Track, error) {
	var tracks []Track
	for _, path := range paths {
		loaded, err := LoadFile(path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		tracks = append(tracks, loaded...)
	}
	return Merge(tracks), nil
}

// LoadFile loads one archive, detecting its format.
func LoadFile(path string) ([]Track, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	reader := bufio.NewReaderSize(f, 1<<20)
	peek, _ := reader.Peek(4096)
	trimmed := strings.TrimLeft(strings.TrimPrefix(string(peek), "\ufeff"), " \t\r\n")
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		return loadJSON(reader)
	}
	if strings.Contains(strings.SplitN(trimmed, "\n", 2)[0], ",") {
		return loadCSV(reader)
	}
	return loadJSON(reader)
}

// Merge combines tracks with the same ID, sorts and dedupes their points.
func Merge(tracks []Track) []Track {
	c := newCollector()
	for _, track := range tracks {
		for _, point := range track.Points {
			c.add(track.ID, track.Callsign, track.TypeCode, point)
		}
	}
	return c.result()
}

// At interpolates the aircraft position at when. It reports false outside the
// track's time range.
func (t Track) At(when time.Time) (Point, bool) {
	if len(t.Points) == 0 {
		return Point{}, false
	}
	if when.Before(t.Points[0].Time) || when.After(t.Points[len(t.Points)-1].Time) {
		return Point{}, false
	}
	i := sort.Search(len(t.Points), func(i int) bool { return !t.Points[i].Time.Before(when) })
	if i == 0 {
		return t.Points[0], true
	}
	a, b := t.Points[i-1], t.Points[i]
	span := b.Time.Sub(a.Time)
	if span <= 0 {
		return b, true
	}
	f := float64(when.Sub(a.Time)) / float64(span)
	return Point{
		Time:        when,
		Lat:         a.Lat + (b.Lat-a.Lat)*f,
		Lon:         a.Lon + (b.Lon-a.Lon)*f,
		AltM:        a.AltM + (b.AltM-a.AltM)*f,
		GroundSpeed: a.GroundSpeed + (b.GroundSpeed-a.GroundSpeed)*f,
		TrackDeg:    a.TrackDeg,
	}, true
}

// TrackBounds returns the geographic extent of a set of tracks.
func TrackBounds(tracks []Track) (minLat, minLon, maxLat, maxLon float64, ok bool) {
	for _, track := range tracks {
		for _, point := range track.Points {
			if !ok {
				minLat, maxLat = point.Lat, point.Lat
				minLon, maxLon = point.Lon, point.Lon
				ok = true
				continue
			}
			minLat = math.Min(minLat, point.Lat)
			maxLat = math.Max(maxLat, point.Lat)
			minLon = math.Min(minLon, point.Lon)
			maxLon = math.Max(maxLon, point.Lon)
		}
	}
	return
}

type collector struct {
	tracks map[string]*Track
}

func newCollector() *collector {
	return &collector{tracks: map[string]*Track{}}
}

func (c *collector) add(id, callsign, typeCode string, point Point) {
	id = strings.ToUpper(strings.TrimSpace(id))
	if id == "" || point.Time.IsZero() || (point.Lat == 0 && point.Lon == 0) {
		return
	}
	if point.Lat < -90 || point.Lat > 90 || point.Lon < -180 || point.Lon > 180 {
		return
	}
	track := c.tracks[id]
	if track == nil {
		track = &Track{ID: id}
		c.tracks[id] = track
	}
	if callsign = strings.TrimSpace(callsign); callsign != "" {
		track.Callsign = callsign
	}
	if typeCode = strings.TrimSpace(typeCode); typeCode != "" {
		track.TypeCode = typeCode
	}
	track.Points = append(track.Points, point)
}

func (c *collector) result() []Track {
	out := make([]Track, 0, len(c.tracks))
	for _, track := range c.tracks {
		sort.SliceStable(track.Points, func(i, j int) bool {
			return track.Points[i].Time.Before(track.Points[j].Time)
		})
		points := track.Points[:0]
		for _, point := range track.Points {
			if len(points) > 0 && point.Time.Equal(points[len(points)-1].Time) {
				points[len(points)-1] = point
				continue
			}
			points = append(points, point)
		}
		track.Points = points
		if len(track.Points) >= 1 {
			out = append(out, *track)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func loadJSON(r io.Reader) ([]Track, error) {
	decoder := json.NewDecoder(r)
	decoder.UseNumber()
	c := newCollector()
	for {
		var value any
		err := decoder.Decode(&value)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("invalid JSON: %w", err)
		}
		consumeValue(c, value)
	}
	return c.result(), nil
}

func consumeValue(c *collector, value any) {
	switch v := value.(type) {
	case map[string]any:
		if aircraft, ok := v["aircraft"]; ok {
			consumeTar1090(c, v, aircraft)
			return
		}
		if states, ok := v["states"]; ok {
			consumeOpenSky(c, states)
			return
		}
		if tracks, ok := v["tracks"]; ok {
			consumeValue(c, tracks)
			return
		}
		parseRecord(c, v, time.Time{})
	case []any:
		for _, item := range v {
			if row, ok := item.([]any); ok {
				consumeOpenSkyRow(c, row)
				continue
			}
			consumeValue(c, item)
		}
	}
}

func consumeTar1090(c *collector, root map[string]any, aircraft any) {
	now := timeField(root, "now", "time")
	if now.IsZero() {
		now = time.Now()
	}
	items, ok := aircraft.([]any)
	if !ok {
		return
	}
	for _, item := range items {
		record, ok := item.(map[string]any)
		if !ok {
			continue
		}
		when := now
		if seen := floatField(record, "seen_pos", "seen"); seen > 0 {
			when = now.Add(-time.Duration(seen * float64(time.Second)))
		}
		parseRecord(c, record, when)
	}
}

func consumeOpenSky(c *collector, states any) {
	rows, ok := states.([]any)
	if !ok {
		return
	}
	for _, row := range rows {
		if fields, ok := row.([]any); ok {
			consumeOpenSkyRow(c, fields)
		}
	}
}

func consumeOpenSkyRow(c *collector, row []any) {
	if len(row) < 8 {
		return
	}
	at := func(i int) any {
		if i < len(row) {
			return row[i]
		}
		return nil
	}
	id := stringAny(at(0))
	callsign := strings.TrimSpace(stringAny(at(1)))
	when := timeAny(at(3))
	if when.IsZero() {
		when = timeAny(at(4))
	}
	lon := floatAny(at(5))
	lat := floatAny(at(6))
	alt := floatAny(at(7))
	if alt == 0 {
		alt = floatAny(at(13))
	}
	if when.IsZero() || (lat == 0 && lon == 0) {
		return
	}
	c.add(id, callsign, "", Point{
		Time: when, Lat: lat, Lon: lon, AltM: alt,
		GroundSpeed: floatAny(at(9)), TrackDeg: floatAny(at(10)),
	})
}

func parseRecord(c *collector, record map[string]any, snapshotTime time.Time) {
	id := stringField(record, "hex", "icao24", "icao", "id", "aircraft", "icao_hex")
	if id == "" {
		return
	}
	callsign := stringField(record, "flight", "callsign", "call")
	typeCode := stringField(record, "t", "type", "typecode", "type_code")
	if points, ok := record["points"].([]any); ok {
		for _, item := range points {
			if point, ok := item.(map[string]any); ok {
				parseRecordPoint(c, id, callsign, typeCode, point, snapshotTime)
			}
		}
		return
	}
	if _, ok := record["lat"]; !ok {
		if _, ok := record["latitude"]; !ok {
			return
		}
	}
	parseRecordPoint(c, id, callsign, typeCode, record, snapshotTime)
}

func parseRecordPoint(c *collector, id, callsign, typeCode string, record map[string]any, snapshotTime time.Time) {
	lat := floatField(record, "lat", "latitude")
	lon := floatField(record, "lon", "lng", "longitude", "long")
	if lat == 0 && lon == 0 {
		return
	}
	when := snapshotTime
	if when.IsZero() {
		when = timeField(record, "time", "timestamp", "ts", "t")
		if when.IsZero() {
			if seen := floatField(record, "seen_pos", "seen"); seen > 0 {
				when = time.Now().Add(-time.Duration(seen * float64(time.Second)))
			}
		}
	}
	if when.IsZero() {
		return
	}
	c.add(id, callsign, typeCode, Point{
		Time:        when,
		Lat:         lat,
		Lon:         lon,
		AltM:        altitudeField(record),
		GroundSpeed: speedField(record),
		TrackDeg:    floatField(record, "track", "true_track", "heading"),
	})
}

func altitudeField(record map[string]any) float64 {
	for _, key := range []string{"alt_m", "altitude_m", "geo_altitude", "baro_altitude", "altitude", "alt"} {
		if v, ok := record[key]; ok {
			return floatAny(v)
		}
	}
	for _, key := range []string{"alt_baro", "alt_geom", "alt_ft", "altitude_ft"} {
		if v, ok := record[key]; ok {
			if s, isString := v.(string); isString && strings.EqualFold(strings.TrimSpace(s), "ground") {
				return 0
			}
			return floatAny(v) * 0.3048
		}
	}
	return 0
}

func speedField(record map[string]any) float64 {
	if v, ok := record["gs"]; ok { // tar1090: knots
		return floatAny(v) * 0.514444
	}
	for _, key := range []string{"ground_speed", "velocity", "speed"} { // m/s
		if v, ok := record[key]; ok {
			return floatAny(v)
		}
	}
	return 0
}

func stringField(record map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := record[key]; ok {
			if s := strings.TrimSpace(stringAny(v)); s != "" {
				return s
			}
		}
	}
	return ""
}

func floatField(record map[string]any, keys ...string) float64 {
	for _, key := range keys {
		if v, ok := record[key]; ok {
			if f := floatAny(v); f != 0 {
				return f
			}
		}
	}
	return 0
}

func timeField(record map[string]any, keys ...string) time.Time {
	for _, key := range keys {
		if v, ok := record[key]; ok {
			if t := timeAny(v); !t.IsZero() {
				return t
			}
		}
	}
	return time.Time{}
}

func floatAny(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case float32:
		return float64(t)
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case json.Number:
		f, _ := t.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return f
	}
	return 0
}

func stringAny(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	}
	return ""
}

func timeAny(v any) time.Time {
	switch t := v.(type) {
	case json.Number:
		f, _ := t.Float64()
		return epochTime(f)
	case float64:
		return epochTime(t)
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return time.Time{}
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return epochTime(f)
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
			if parsed, err := time.Parse(layout, s); err == nil {
				return parsed
			}
		}
	}
	return time.Time{}
}

func epochTime(f float64) time.Time {
	if f <= 0 {
		return time.Time{}
	}
	switch {
	case f > 1e17: // nanoseconds
		return time.Unix(0, int64(f))
	case f > 1e14: // microseconds
		return time.Unix(0, int64(f*1000))
	case f > 1e11: // milliseconds
		return time.UnixMilli(int64(f))
	default: // seconds, possibly fractional
		whole := int64(f)
		return time.Unix(whole, int64((f-float64(whole))*1e9))
	}
}

func loadCSV(r io.Reader) ([]Track, error) {
	reader := csv.NewReader(r)
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		return nil, err
	}
	index := map[string]int{}
	for i, name := range header {
		index[strings.ToLower(strings.TrimSpace(name))] = i
	}
	c := newCollector()
	for {
		row, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		record := map[string]any{}
		for name, i := range index {
			if i < len(row) {
				record[name] = row[i]
			}
		}
		parseRecord(c, record, time.Time{})
	}
	return c.result(), nil
}
