// Package solvers turns textual and metadata clues into ranked coordinate
// candidates using only free, keyless sources: Nominatim, Overpass, local
// Tachyon, phone number prefixes and Open-Meteo.
package solvers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wiyw/geohunt/internal/store"
)

// Candidate is one possible location for the scanned media.
type Candidate struct {
	Source       string  `json:"source"`
	Name         string  `json:"name"`
	Country      string  `json:"country,omitempty"`
	Region       string  `json:"region,omitempty"`
	Lat          float64 `json:"lat"`
	Lng          float64 `json:"lng"`
	Confidence   float64 `json:"confidence"`
	RadiusMeters float64 `json:"radius_m,omitempty"`
	Reasoning    string  `json:"reasoning,omitempty"`
}

// FormatRadius renders an uncertainty radius for humans.
func FormatRadius(meters float64) string {
	switch {
	case meters <= 0:
		return "unknown"
	case meters < 1000:
		return fmt.Sprintf("±%.0f m", meters)
	case meters < 10000:
		return fmt.Sprintf("±%.1f km", meters/1000)
	default:
		return fmt.Sprintf("±%.0f km", meters/1000)
	}
}

// NominatimPlace is one result from the Nominatim search API.
type NominatimPlace struct {
	PlaceID     int64             `json:"place_id"`
	DisplayName string            `json:"display_name"`
	Name        string            `json:"name"`
	Lat         string            `json:"lat"`
	Lon         string            `json:"lon"`
	Type        string            `json:"type"`
	Class       string            `json:"class"`
	Address     map[string]string `json:"address"`
}

// Coords parses the string coordinates Nominatim returns.
func (p NominatimPlace) Coords() (float64, float64) {
	lat, _ := strconv.ParseFloat(p.Lat, 64)
	lng, _ := strconv.ParseFloat(p.Lon, 64)
	return lat, lng
}

// OSM talks to the public OpenStreetMap services, rate-limited and cached.
type OSM struct {
	HTTP      *http.Client
	Store     *store.Store
	Offline   bool
	UserAgent string
}

var (
	nominatimMu   sync.Mutex
	nominatimLast time.Time
)

// NewOSM builds a solver. st may be nil (no cache).
func NewOSM(st *store.Store, offline bool) *OSM {
	return &OSM{
		HTTP:      &http.Client{Timeout: 60 * time.Second},
		Store:     st,
		Offline:   offline,
		UserAgent: "geohunt/1.0 (OSINT geolocation CLI; https://github.com/wiyw/geohunt)",
	}
}

func (o *OSM) waitNominatim(ctx context.Context) error {
	nominatimMu.Lock()
	defer nominatimMu.Unlock()
	if wait := time.Until(nominatimLast.Add(time.Second)); wait > 0 {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	nominatimLast = time.Now()
	return nil
}

func (o *OSM) cachedJSON(key string) ([]byte, bool) {
	if o.Store == nil {
		return nil, false
	}
	return o.Store.GetCache(key)
}

func (o *OSM) cacheJSON(key string, value []byte, ttl time.Duration) {
	if o.Store == nil {
		return
	}
	_ = o.Store.PutCache(key, value, ttl)
}

// Search queries Nominatim (1 request per second, as its usage policy asks).
func (o *OSM) Search(ctx context.Context, query string, limit int) ([]NominatimPlace, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 5
	}
	params := url.Values{}
	params.Set("q", query)
	params.Set("format", "jsonv2")
	params.Set("limit", strconv.Itoa(limit))
	params.Set("addressdetails", "1")
	params.Set("accept-language", "en")
	body, err := o.nominatim(ctx, "search", params,
		fmt.Sprintf("nominatim:search:%s:%d", strings.ToLower(query), limit), 7*24*time.Hour)
	if err != nil {
		return nil, err
	}
	var places []NominatimPlace
	if err := json.Unmarshal(body, &places); err != nil {
		return nil, err
	}
	return places, nil
}

// Reverse geocodes coordinates (also rate-limited).
func (o *OSM) Reverse(ctx context.Context, lat, lng float64) (NominatimPlace, error) {
	params := url.Values{}
	params.Set("lat", fmt.Sprintf("%.6f", lat))
	params.Set("lon", fmt.Sprintf("%.6f", lng))
	params.Set("format", "jsonv2")
	params.Set("addressdetails", "1")
	params.Set("accept-language", "en")
	body, err := o.nominatim(ctx, "reverse", params,
		fmt.Sprintf("nominatim:reverse:%.5f,%.5f", lat, lng), 30*24*time.Hour)
	if err != nil {
		return NominatimPlace{}, err
	}
	var place NominatimPlace
	if err := json.Unmarshal(body, &place); err != nil {
		return NominatimPlace{}, err
	}
	return place, nil
}

// SearchStructured geocodes a street inside a city, which is far more precise
// than one free-text query.
func (o *OSM) SearchStructured(ctx context.Context, street, city, country string, limit int) ([]NominatimPlace, error) {
	street = strings.TrimSpace(street)
	city = strings.TrimSpace(city)
	country = strings.TrimSpace(country)
	if street == "" && city == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 3
	}
	params := url.Values{}
	if street != "" {
		params.Set("street", street)
	}
	if city != "" {
		params.Set("city", city)
	}
	if country != "" {
		params.Set("country", country)
	}
	params.Set("format", "jsonv2")
	params.Set("limit", strconv.Itoa(limit))
	params.Set("addressdetails", "1")
	params.Set("accept-language", "en")
	cacheKey := fmt.Sprintf("nominatim:structured:%s|%s|%s:%d",
		strings.ToLower(street), strings.ToLower(city), strings.ToLower(country), limit)
	body, err := o.nominatim(ctx, "search", params, cacheKey, 7*24*time.Hour)
	if err != nil {
		return nil, err
	}
	var places []NominatimPlace
	if err := json.Unmarshal(body, &places); err != nil {
		return nil, err
	}
	return places, nil
}

// SearchNear geocodes a query but only inside a box around a point, so a
// place name cannot match the other side of the world.
func (o *OSM) SearchNear(ctx context.Context, query string, lat, lng, radiusDeg float64, limit int) ([]NominatimPlace, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	if radiusDeg <= 0 {
		radiusDeg = 0.3
	}
	if limit <= 0 {
		limit = 3
	}
	params := url.Values{}
	params.Set("q", query)
	params.Set("format", "jsonv2")
	params.Set("limit", strconv.Itoa(limit))
	params.Set("addressdetails", "1")
	params.Set("accept-language", "en")
	params.Set("viewbox", fmt.Sprintf("%.6f,%.6f,%.6f,%.6f",
		lng-radiusDeg, lat+radiusDeg, lng+radiusDeg, lat-radiusDeg))
	params.Set("bounded", "1")
	cacheKey := fmt.Sprintf("nominatim:near:%s:%.4f,%.4f:%.3f:%d",
		strings.ToLower(query), lat, lng, radiusDeg, limit)
	body, err := o.nominatim(ctx, "search", params, cacheKey, 7*24*time.Hour)
	if err != nil {
		return nil, err
	}
	var places []NominatimPlace
	if err := json.Unmarshal(body, &places); err != nil {
		return nil, err
	}
	return places, nil
}

// nominatim performs one rate-limited, cached request to the public API.
func (o *OSM) nominatim(ctx context.Context, endpoint string, params url.Values, cacheKey string, ttl time.Duration) ([]byte, error) {
	if o.Offline {
		return nil, fmt.Errorf("offline mode: Nominatim disabled")
	}
	if data, ok := o.cachedJSON(cacheKey); ok {
		return data, nil
	}
	if err := o.waitNominatim(ctx); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"https://nominatim.openstreetmap.org/"+endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", o.UserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := o.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("nominatim: %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	o.cacheJSON(cacheKey, body, ttl)
	return body, nil
}

// PlaceCandidates searches Nominatim for several queries and converts the
// results into candidates.
func (o *OSM) PlaceCandidates(ctx context.Context, queries []string, maxPerQuery int) []Candidate {
	var out []Candidate
	seen := map[string]bool{}
	for _, query := range queries {
		places, err := o.Search(ctx, query, maxPerQuery)
		if err != nil {
			continue
		}
		for _, place := range places {
			lat, lng := place.Coords()
			key := fmt.Sprintf("%d:%s:%.4f:%.4f", place.PlaceID, place.DisplayName, lat, lng)
			if seen[key] {
				continue
			}
			seen[key] = true
			if candidate, ok := PlaceCandidate(place, "Nominatim"); ok {
				out = append(out, candidate)
			}
		}
	}
	return out
}

// PlaceCandidate converts one Nominatim hit into a candidate, with a radius
// that reflects how specific the result is.
func PlaceCandidate(place NominatimPlace, source string) (Candidate, bool) {
	lat, lng := place.Coords()
	if lat == 0 && lng == 0 {
		return Candidate{}, false
	}
	confidence := 0.35
	radius := 3000.0
	switch place.Class {
	case "boundary":
		confidence = 0.30
		radius = 50000
	case "place":
		confidence = 0.45
		radius = 10000
	case "amenity", "tourism", "building", "highway", "railway", "shop", "leisure", "historic":
		confidence = 0.55
		radius = 800
	}
	switch place.Type {
	case "attraction", "museum", "monument", "memorial", "tower", "viewpoint",
		"artwork", "station", "airport", "hotel", "church", "cathedral",
		"theatre", "university", "hospital", "townhall", "castle", "fort",
		"marketplace", "square", "park", "stadium":
		radius = 400
		if confidence < 0.5 {
			confidence = 0.5
		}
	case "city", "town", "village", "hamlet", "administrative":
		radius = 10000
	case "country":
		radius = 50000
	}
	name := place.DisplayName
	if name == "" {
		name = place.Name
	}
	return Candidate{
		Source:       "nominatim",
		Name:         name,
		Country:      place.Address["country"],
		Region:       firstNonEmpty(place.Address["state"], place.Address["city"], place.Address["region"]),
		Lat:          lat,
		Lng:          lng,
		Confidence:   confidence,
		RadiusMeters: radius,
		Reasoning:    source + ": " + name,
	}, true
}

// OverpassElement is one element returned by the Overpass API.
type OverpassElement struct {
	Type   string            `json:"type"`
	ID     int64             `json:"id"`
	Lat    float64           `json:"lat"`
	Lon    float64           `json:"lon"`
	Center *OverpassCenter   `json:"center"`
	Tags   map[string]string `json:"tags"`
}

// OverpassCenter is the centroid of a way or relation.
type OverpassCenter struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
}

// Coords returns the element's position.
func (e OverpassElement) Coords() (float64, float64) {
	if e.Center != nil {
		return e.Center.Lat, e.Center.Lon
	}
	return e.Lat, e.Lon
}

// Label is a human name for the element.
func (e OverpassElement) Label() string {
	if name := e.Tags["name"]; name != "" {
		return name
	}
	for _, key := range []string{"amenity", "shop", "tourism", "office", "leisure", "railway", "highway", "place"} {
		if value := e.Tags[key]; value != "" {
			return value
		}
	}
	return e.Type
}

var overpassEndpoints = []string{
	"https://overpass-api.de/api/interpreter",
	"https://overpass.kumi.systems/api/interpreter",
}

// Overpass runs a raw Overpass QL query, trying mirrors on failure.
func (o *OSM) Overpass(ctx context.Context, query string) ([]OverpassElement, error) {
	if o.Offline {
		return nil, fmt.Errorf("offline mode: Overpass disabled")
	}
	sum := sha256.Sum256([]byte(query))
	cacheKey := "overpass:" + hex.EncodeToString(sum[:])
	if data, ok := o.cachedJSON(cacheKey); ok {
		var elements []OverpassElement
		if json.Unmarshal(data, &elements) == nil {
			return elements, nil
		}
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(3 * time.Second):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		for _, endpoint := range overpassEndpoints {
			form := url.Values{}
			form.Set("data", query)
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Accept", "application/json")
			req.Header.Set("User-Agent", o.UserAgent)
			resp, err := o.HTTP.Do(req)
			if err != nil {
				lastErr = err
				continue
			}
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
			_ = resp.Body.Close()
			if readErr != nil {
				lastErr = readErr
				continue
			}
			if resp.StatusCode >= 400 {
				lastErr = fmt.Errorf("overpass %s: %s", endpoint, resp.Status)
				continue
			}
			if trimmed := bytes.TrimSpace(body); len(trimmed) == 0 || trimmed[0] != '{' {
				snippet := strings.TrimSpace(string(trimmed))
				if strings.Contains(snippet, "<") {
					snippet = htmlText(snippet)
				}
				if len(snippet) > 160 {
					snippet = snippet[:160] + "…"
				}
				lastErr = fmt.Errorf("overpass %s returned a non-JSON reply: %s", endpoint, snippet)
				continue
			}
			var payload struct {
				Elements []OverpassElement `json:"elements"`
				Remark   string            `json:"remark"`
			}
			if err := json.Unmarshal(body, &payload); err != nil {
				lastErr = err
				continue
			}
			o.cacheJSON(cacheKey, body, 24*time.Hour)
			return payload.Elements, nil
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("overpass: no endpoint answered")
	}
	return nil, lastErr
}

// OverpassAround intersects OSM features matching tags (and name hints)
// within radius meters of a point, clustering nearby matches.
func (o *OSM) OverpassAround(ctx context.Context, lat, lng float64, radius int, tags, nameHints []string, limit int) ([]Candidate, error) {
	if radius <= 0 {
		radius = 150
	}
	var clauses []string
	for _, tag := range tags {
		key, value, ok := strings.Cut(tag, "=")
		if !ok || key == "" || value == "" {
			continue
		}
		clauses = append(clauses, fmt.Sprintf(`nwr["%s"="%s"](around:%d,%.6f,%.6f);`,
			escapeQL(key), escapeQL(value), radius, lat, lng))
	}
	for _, hint := range nameHints {
		hint = strings.TrimSpace(hint)
		if len(hint) < 3 {
			continue
		}
		clauses = append(clauses, fmt.Sprintf(`nwr["name"~"%s",i](around:%d,%.6f,%.6f);`,
			escapeQL(regexpQuote(hint)), radius, lat, lng))
	}
	if len(clauses) == 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = 200
	}
	query := fmt.Sprintf("[out:json][timeout:25];(%s);out center tags %d;",
		strings.Join(clauses, "\n"), limit)
	elements, err := o.Overpass(ctx, query)
	if err != nil {
		return nil, err
	}
	return clusterElements(elements), nil
}

// RefineAround narrows a coarse candidate: it intersects the clue tags in a
// wide ring around the anchor, then re-queries tightly around the best cluster
// to snap onto the actual feature.
func (o *OSM) RefineAround(ctx context.Context, anchor Candidate, tags, nameHints []string, radius int) (Candidate, bool) {
	if radius <= 0 {
		radius = 500
	}
	clusters, err := o.OverpassAround(ctx, anchor.Lat, anchor.Lng, radius, tags, nameHints, 500)
	if err != nil || len(clusters) == 0 {
		return Candidate{}, false
	}
	best := clusters[0]
	tight, err := o.OverpassAround(ctx, best.Lat, best.Lng, 80, tags, nameHints, 200)
	if err == nil && len(tight) > 0 && tight[0].Confidence >= best.Confidence {
		best = tight[0]
		best.RadiusMeters = 60
		best.Reasoning = "tight 80 m intersection: " + best.Reasoning
		exact, exactErr := o.OverpassAround(ctx, best.Lat, best.Lng, 30, tags, nameHints, 100)
		if exactErr == nil && len(exact) > 0 && exact[0].Confidence >= best.Confidence {
			best = exact[0]
			best.RadiusMeters = 30
			best.Reasoning = "exact 30 m intersection: " + best.Reasoning
		}
	} else {
		best.RadiusMeters = 120
	}
	return best, true
}

// tagSpecificity says how much a matching OSM key narrows a place: a museum
// is far more distinctive than yet another park or bridge.
func tagSpecificity(key string) float64 {
	switch key {
	case "amenity", "shop", "tourism", "railway", "office", "historic", "aeroway":
		return 1.3
	case "leisure", "man_made", "highway", "natural", "waterway", "place", "building":
		return 0.7
	default:
		return 1.0
	}
}

func clusterElements(elements []OverpassElement) []Candidate {
	type cluster struct {
		lat, lng float64
		latSum   float64
		lngSum   float64
		count    int
		names    map[string]bool
		kinds    map[string]bool
	}
	clusters := map[string]*cluster{}
	const cell = 0.001 // roughly 100 m

	for _, element := range elements {
		lat, lng := element.Coords()
		if lat == 0 && lng == 0 {
			continue
		}
		key := fmt.Sprintf("%d:%d", int(lat/cell), int(lng/cell))
		c := clusters[key]
		if c == nil {
			c = &cluster{lat: lat, lng: lng, names: map[string]bool{}, kinds: map[string]bool{}}
			clusters[key] = c
		}
		c.count++
		c.latSum += lat
		c.lngSum += lng
		if name := element.Tags["name"]; name != "" {
			c.names[name] = true
		}
		for _, key := range []string{"amenity", "shop", "tourism", "railway", "highway", "leisure", "office", "place", "man_made"} {
			if value := element.Tags[key]; value != "" {
				c.kinds[key+"="+value] = true
			}
		}
	}

	out := make([]Candidate, 0, len(clusters))
	for _, c := range clusters {
		weightedKinds := 0.0
		for kind := range c.kinds {
			key, _, _ := strings.Cut(kind, "=")
			weightedKinds += tagSpecificity(key)
		}
		score := 0.35 + 0.06*weightedKinds + 0.05*float64(len(c.names))
		if score > 0.88 {
			score = 0.88
		}
		names := make([]string, 0, len(c.names))
		for name := range c.names {
			names = append(names, name)
		}
		sort.Strings(names)
		name := "unnamed cluster"
		if len(names) > 0 {
			name = names[0]
		}
		kinds := make([]string, 0, len(c.kinds))
		for kind := range c.kinds {
			kinds = append(kinds, kind)
		}
		sort.Strings(kinds)
		out = append(out, Candidate{
			Source:       "overpass",
			Name:         name,
			Lat:          c.latSum / float64(c.count),
			Lng:          c.lngSum / float64(c.count),
			Confidence:   score,
			RadiusMeters: 120,
			Reasoning:    fmt.Sprintf("%d OSM feature(s) intersect here: %s", c.count, strings.Join(kinds, ", ")),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Confidence > out[j].Confidence })
	return out
}

var clueTagMap = map[string][]string{
	"cafe":         {"amenity=cafe"},
	"coffee":       {"amenity=cafe"},
	"restaurant":   {"amenity=restaurant"},
	"fast food":    {"amenity=fast_food"},
	"bank":         {"amenity=bank"},
	"pharmacy":     {"amenity=pharmacy"},
	"hospital":     {"amenity=hospital"},
	"school":       {"amenity=school"},
	"university":   {"amenity=university"},
	"church":       {"amenity=place_of_worship"},
	"mosque":       {"amenity=place_of_worship"},
	"temple":       {"amenity=place_of_worship"},
	"hotel":        {"tourism=hotel"},
	"hostel":       {"tourism=hostel"},
	"museum":       {"tourism=museum"},
	"train":        {"railway=station"},
	"railway":      {"railway=station"},
	"subway":       {"railway=subway_entrance"},
	"metro":        {"railway=subway_entrance"},
	"bus":          {"amenity=bus_station"},
	"airport":      {"aeroway=aerodrome"},
	"park":         {"leisure=park"},
	"supermarket":  {"shop=supermarket"},
	"market":       {"amenity=marketplace"},
	"gas station":  {"amenity=fuel"},
	"petrol":       {"amenity=fuel"},
	"fuel":         {"amenity=fuel"},
	"police":       {"amenity=police"},
	"fire station": {"amenity=fire_station"},
	"post office":  {"amenity=post_office"},
	"library":      {"amenity=library"},
	"bar":          {"amenity=bar"},
	"pub":          {"amenity=pub"},
	"parking":      {"amenity=parking"},
	"beach":        {"natural=beach"},
	"harbour":      {"harbour=yes"},
	"harbor":       {"harbour=yes"},
	"port":         {"harbour=yes"},
	"stadium":      {"leisure=stadium"},
	"theatre":      {"amenity=theatre"},
	"theater":      {"amenity=theatre"},
	"cinema":       {"amenity=cinema"},
	"bridge":       {"man_made=bridge"},
	"tower":        {"man_made=tower"},
	"lighthouse":   {"man_made=lighthouse"},
	"monument":     {"historic=monument"},
	"castle":       {"historic=castle"},
}

// TagsFromClues maps free-text clues onto OSM tag filters.
func TagsFromClues(clues []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, clue := range clues {
		lower := strings.ToLower(clue)
		for word, tags := range clueTagMap {
			if mentionsWord(lower, word) {
				for _, tag := range tags {
					if !seen[tag] {
						seen[tag] = true
						out = append(out, tag)
					}
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// htmlText strips tags so an Overpass HTML error page reads as plain text.
func htmlText(s string) string {
	var b strings.Builder
	inTag := false
	for _, r := range s {
		switch r {
		case '<':
			inTag = true
		case '>':
			inTag = false
			b.WriteRune(' ')
		default:
			if !inTag {
				b.WriteRune(r)
			}
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func escapeQL(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}

func regexpQuote(s string) string {
	replacer := strings.NewReplacer(
		`\`, `\\`, `.`, `\.`, `+`, `\+`, `*`, `\*`, `?`, `\?`,
		`(`, `\(`, `)`, `\)`, `[`, `\[`, `]`, `\]`, `{`, `\{`, `}`, `\}`,
		`|`, `\|`, `^`, `\^`, `$`, `\$`, `"`, `\"`,
	)
	return replacer.Replace(s)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
