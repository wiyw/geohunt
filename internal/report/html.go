// Package report writes a single-file HTML map of the scan results and opens
// links in the platform browser.
package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	htmltemplate "html/template"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Candidate is one ranked location in the report.
type Candidate struct {
	Name         string
	Country      string
	Region       string
	Source       string
	Lat          float64
	Lng          float64
	Confidence   float64
	RadiusMeters float64
	Reasoning    string
}

// StreetViewURL is a Google Street View panorama at the coordinate.
func (c Candidate) StreetViewURL() string { return StreetViewURL(c.Lat, c.Lng) }

// AppleLookAroundURL opens Apple Maps where Look Around is available.
func (c Candidate) AppleLookAroundURL() string { return AppleLookAroundURL(c.Lat, c.Lng) }

// OSMURL opens OpenStreetMap at the coordinate.
func (c Candidate) OSMURL() string { return OSMURL(c.Lat, c.Lng) }

// MapillaryURL opens Mapillary's street-level imagery there.
func (c Candidate) MapillaryURL() string {
	return fmt.Sprintf("https://www.mapillary.com/app/?lat=%.6f&lng=%.6f&z=17", c.Lat, c.Lng)
}

// KartaViewURL opens KartaView's street-level imagery there.
func (c Candidate) KartaViewURL() string {
	return fmt.Sprintf("https://kartaview.org/map/@%.6f,%.6f,15z", c.Lat, c.Lng)
}

// MapsURL opens the coordinate in the platform's usual maps app.
func (c Candidate) MapsURL() string { return MapsURL(c.Lat, c.Lng) }

// Radius renders the uncertainty radius, if known.
func (c Candidate) Radius() string {
	switch {
	case c.RadiusMeters <= 0:
		return ""
	case c.RadiusMeters < 1000:
		return fmt.Sprintf("±%.0f m", c.RadiusMeters)
	case c.RadiusMeters < 10000:
		return fmt.Sprintf("±%.1f km", c.RadiusMeters/1000)
	default:
		return fmt.Sprintf("±%.0f km", c.RadiusMeters/1000)
	}
}

// Percent renders the confidence as a rounded percentage.
func (c Candidate) Percent() string { return fmt.Sprintf("%.0f%%", c.Confidence*100) }

// AudioFinding is the audio/Doppler summary shown in the report.
type AudioFinding struct {
	Duration string
	PeakHz   string
	Doppler  string
	Notes    []string
}

// Data is everything the HTML page shows.
type Data struct {
	Input           string
	GeneratedAt     time.Time
	Tier            int
	TierName        string
	Model           string
	Candidates      []Candidate
	Description     string
	CountryGuess    string
	CityGuess       string
	Landmarks       []string
	OCRText         string
	Weather         string
	Audio           []AudioFinding
	Notes           []string
	MetadataSummary string
}

// StreetViewURL builds the Google Street View deep link.
func StreetViewURL(lat, lng float64) string {
	return fmt.Sprintf("https://www.google.com/maps/@?api=1&map_action=pano&viewpoint=%.6f,%.6f", lat, lng)
}

// AppleLookAroundURL builds an Apple Maps link (Look Around where available).
func AppleLookAroundURL(lat, lng float64) string {
	return fmt.Sprintf("https://maps.apple.com/?ll=%.6f,%.6f&q=Look%%20Around&t=k", lat, lng)
}

// OSMURL builds an OpenStreetMap link.
func OSMURL(lat, lng float64) string {
	return fmt.Sprintf("https://www.openstreetmap.org/?mlat=%.6f&mlon=%.6f#map=17/%.6f/%.6f", lat, lng, lat, lng)
}

// MapsURL builds a map link: Apple Maps on macOS, Google Maps elsewhere.
func MapsURL(lat, lng float64) string {
	if runtime.GOOS == "darwin" {
		return fmt.Sprintf("https://maps.apple.com/?ll=%.6f,%.6f&q=%.6f,%.6f", lat, lng, lat, lng)
	}
	return fmt.Sprintf("https://www.google.com/maps/search/?api=1&query=%.6f,%.6f", lat, lng)
}

// OpenBrowser opens a URL or file with the platform's default handler.
func OpenBrowser(target string) error {
	if strings.TrimSpace(target) == "" {
		return fmt.Errorf("nothing to open")
	}
	if !strings.Contains(target, "://") {
		if abs, err := filepath.Abs(target); err == nil {
			target = abs
		}
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", target)
	case "windows":
		cmd = exec.Command("cmd", "/c", "start", "", target)
	default:
		cmd = exec.Command("xdg-open", target)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("could not open %s: %w", target, err)
	}
	return nil
}

type pin struct {
	Rank            int     `json:"rank"`
	Name            string  `json:"name"`
	Country         string  `json:"country"`
	Region          string  `json:"region"`
	Source          string  `json:"source"`
	Lat             float64 `json:"lat"`
	Lng             float64 `json:"lng"`
	Confidence      float64 `json:"confidence"`
	Reasoning       string  `json:"reasoning"`
	StreetView      string  `json:"streetView"`
	AppleLookAround string  `json:"appleLookAround"`
	OSM             string  `json:"osm"`
	Maps            string  `json:"maps"`
	Radius          string  `json:"radius"`
}

type pageData struct {
	Data
	Pins           htmltemplate.JS
	OCRExcerpt     string
	GeneratedLabel string
}

// Generate writes the self-contained HTML map to path. All scan data is
// embedded in the file; only the map tiles and the Leaflet library load from
// the network, with a text fallback when they cannot.
func Generate(path string, data Data) error {
	pins := make([]pin, 0, len(data.Candidates))
	for i, c := range data.Candidates {
		pins = append(pins, pin{
			Rank: i + 1, Name: c.Name, Country: c.Country, Region: c.Region,
			Source: c.Source, Lat: c.Lat, Lng: c.Lng, Confidence: c.Confidence,
			Reasoning: c.Reasoning, StreetView: c.StreetViewURL(),
			AppleLookAround: c.AppleLookAroundURL(), OSM: c.OSMURL(),
			Maps: c.MapsURL(), Radius: c.Radius(),
		})
	}
	pinsJSON, err := json.Marshal(pins)
	if err != nil {
		return err
	}
	page := pageData{
		Data:           data,
		Pins:           htmltemplate.JS(pinsJSON),
		OCRExcerpt:     excerpt(data.OCRText, 1800),
		GeneratedLabel: data.GeneratedAt.Format("2006-01-02 15:04:05"),
	}
	var buf bytes.Buffer
	if err := pageTemplate.Execute(&buf, page); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

func excerpt(s string, n int) string {
	runes := []rune(strings.TrimSpace(s))
	if len(runes) <= n {
		return string(runes)
	}
	return string(runes[:n]) + "…"
}

var pageTemplate = htmltemplate.Must(htmltemplate.New("report").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>geohunt · {{.Input}}</title>
<link rel="stylesheet" href="https://unpkg.com/leaflet@1.9.4/dist/leaflet.css">
<style>
  :root {
    --bg: #0d1117; --panel: #161b22; --line: #30363d; --text: #e6edf3;
    --muted: #8b949e; --accent: #2f81f7; --green: #3fb950; --amber: #d29922;
  }
  * { box-sizing: border-box; }
  body { margin: 0; background: var(--bg); color: var(--text);
    font: 14px/1.5 -apple-system, BlinkMacSystemFont, "Segoe UI", Helvetica, Arial, sans-serif; }
  .layout { display: flex; height: 100vh; }
  #map { flex: 1 1 auto; min-width: 0; background: #11151b; }
  aside { width: 420px; max-width: 45vw; overflow-y: auto; background: var(--panel);
    border-left: 1px solid var(--line); padding: 20px; }
  h1 { font-size: 18px; margin: 0 0 4px; }
  h2 { font-size: 13px; text-transform: uppercase; letter-spacing: .08em;
    color: var(--muted); margin: 24px 0 8px; }
  .sub { color: var(--muted); font-size: 12px; word-break: break-all; }
  .chip { display: inline-block; border: 1px solid var(--line); border-radius: 999px;
    padding: 1px 9px; font-size: 11px; color: var(--muted); margin: 0 4px 4px 0; }
  .cand { border: 1px solid var(--line); border-radius: 10px; padding: 12px;
    margin-bottom: 10px; background: #0f141b; }
  .cand .top { display: flex; justify-content: space-between; gap: 8px; }
  .cand .name { font-weight: 600; }
  .conf { color: var(--green); font-variant-numeric: tabular-nums; white-space: nowrap; }
  .meta { color: var(--muted); font-size: 12px; margin-top: 2px; }
  .why { color: #c9d1d9; font-size: 12px; margin-top: 6px; }
  .links { margin-top: 8px; display: flex; flex-wrap: wrap; gap: 8px; }
  a { color: var(--accent); text-decoration: none; font-size: 12px; }
  a:hover { text-decoration: underline; }
  .note { color: var(--amber); font-size: 12px; margin-bottom: 4px; }
  pre { white-space: pre-wrap; word-break: break-word; background: #0f141b;
    border: 1px solid var(--line); border-radius: 8px; padding: 10px; font-size: 12px; }
  .mapless { padding: 40px; color: var(--muted); }
  .gh-pin span { display: grid; place-items: center; width: 26px; height: 26px;
    border-radius: 50%; color: #fff; font: 700 12px/1 -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
    border: 2px solid #fff; box-shadow: 0 2px 8px rgba(0,0,0,.35); }
  @media (max-width: 800px) {
    .layout { flex-direction: column; height: auto; }
    #map { height: 45vh; }
    aside { width: 100%; max-width: none; border-left: 0; border-top: 1px solid var(--line); }
  }
</style>
</head>
<body>
<div class="layout">
  <div id="map"></div>
  <aside>
    <h1>geohunt</h1>
    <div class="sub">{{.Input}}</div>
    <div style="margin-top:8px">
      <span class="chip">tier {{.Tier}} · {{.TierName}}</span>
      <span class="chip">model {{.Model}}</span>
      <span class="chip">{{.GeneratedLabel}}</span>
    </div>

    <h2>Analysis</h2>
    {{if .Description}}<div>{{.Description}}</div>{{end}}
    {{if .CountryGuess}}<div class="meta">country guess: {{.CountryGuess}}{{if .CityGuess}} · city guess: {{.CityGuess}}{{end}}</div>{{end}}
    {{if .Landmarks}}<div class="meta">landmarks: {{range $i, $l := .Landmarks}}{{if $i}}, {{end}}{{$l}}{{end}}</div>{{end}}
    {{if .MetadataSummary}}<div class="meta">metadata: {{.MetadataSummary}}</div>{{end}}
    {{if .Weather}}<div class="meta">weather archive: {{.Weather}}</div>{{end}}

    <h2>Candidates ({{len .Candidates}})</h2>
    {{if not .Candidates}}<div class="meta">No coordinates were derived. Try a VLM, OCR with a phone number, or a GPS-tagged file.</div>{{end}}
    {{range .Candidates}}
    <div class="cand">
      <div class="top">
        <span class="name">{{.Name}}</span>
        <span class="conf">{{.Percent}}</span>
      </div>
      <div class="meta">{{printf "%.5f, %.5f" .Lat .Lng}}{{if .Radius}} · {{.Radius}}{{end}}{{if .Country}} · {{.Country}}{{end}}{{if .Region}} · {{.Region}}{{end}} · via {{.Source}}</div>
      {{if .Reasoning}}<div class="why">{{.Reasoning}}</div>{{end}}
      <div class="links">
        <a href="{{.MapsURL}}" target="_blank" rel="noopener">Open in Maps</a>
        <a href="{{.StreetViewURL}}" target="_blank" rel="noopener">Google Street View</a>
        <a href="{{.AppleLookAroundURL}}" target="_blank" rel="noopener">Apple Look Around</a>
        <a href="{{.OSMURL}}" target="_blank" rel="noopener">OpenStreetMap</a>
        <a href="{{.MapillaryURL}}" target="_blank" rel="noopener">Mapillary</a>
        <a href="{{.KartaViewURL}}" target="_blank" rel="noopener">KartaView</a>
      </div>
    </div>
    {{end}}

    {{if .Audio}}
    <h2>Audio / Doppler</h2>
    {{range .Audio}}
    <div class="cand">
      <div class="meta">audio track {{.Duration}} · dominant tone {{.PeakHz}}</div>
      {{if .Doppler}}<div class="why">{{.Doppler}}</div>{{end}}
      {{range .Notes}}<div class="meta">• {{.}}</div>{{end}}
    </div>
    {{end}}
    {{end}}

    {{if .OCRExcerpt}}
    <h2>OCR text</h2>
    <pre>{{.OCRExcerpt}}</pre>
    {{end}}

    {{if .Notes}}
    <h2>Notes</h2>
    {{range .Notes}}<div class="note">• {{.}}</div>{{end}}
    {{end}}
  </aside>
</div>
<script src="https://unpkg.com/leaflet@1.9.4/dist/leaflet.js"></script>
<script>
  const pins = {{.Pins}};
  const mapEl = document.getElementById('map');
  function esc(s) {
    return String(s == null ? '' : s).replace(/[&<>"']/g, function (c) {
      return {'&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'}[c];
    });
  }
  if (window.L && pins) {
    const map = L.map('map', { zoomControl: true }).setView(
      pins.length ? [pins[0].lat, pins[0].lng] : [20, 0],
      pins.length ? 13 : 2
    );
    L.tileLayer('https://tile.openstreetmap.org/{z}/{x}/{y}.png', {
      maxZoom: 19,
      attribution: '&copy; <a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a> contributors'
    }).addTo(map);
    function haversine(a, b) {
      const rad = Math.PI / 180;
      const dLat = (b[0] - a[0]) * rad;
      const dLon = (b[1] - a[1]) * rad;
      const h = Math.sin(dLat / 2) * Math.sin(dLat / 2) +
        Math.cos(a[0] * rad) * Math.cos(b[0] * rad) * Math.sin(dLon / 2) * Math.sin(dLon / 2);
      return 2 * 6371000 * Math.asin(Math.min(1, Math.sqrt(h)));
    }
    const bounds = [];
    pins.forEach(function (p) {
      const colour = p.rank === 1 ? '#0e6b5c' : (p.confidence >= 0.6 ? '#8a6d1f' : '#6b7280');
      const icon = L.divIcon({
        className: 'gh-pin',
        html: '<span style="background:' + colour + '">' + p.rank + '</span>',
        iconSize: [26, 26],
        iconAnchor: [13, 13],
        popupAnchor: [0, -13]
      });
      const marker = L.marker([p.lat, p.lng], { icon: icon }).addTo(map);
      marker.bindPopup(
        '<b>#' + p.rank + ' ' + esc(p.name) + '</b><br>' +
        'confidence ' + (p.confidence * 100).toFixed(0) + '%' +
        (p.radius ? ' · ' + esc(p.radius) : '') + '<br>' +
        '<a href="' + esc(p.maps) + '" target="_blank" rel="noopener">Maps</a> · ' +
        '<a href="' + esc(p.streetView) + '" target="_blank" rel="noopener">Street View</a> · ' +
        '<a href="' + esc(p.appleLookAround) + '" target="_blank" rel="noopener">Apple Look Around</a> · ' +
        '<a href="' + esc(p.osm) + '" target="_blank" rel="noopener">OSM</a>'
      );
      if (p.rank === 1) {
        marker.openPopup();
      }
      bounds.push([p.lat, p.lng]);
    });
    if (bounds.length > 1) {
      let spread = 0;
      for (let i = 1; i < bounds.length; i++) {
        spread = Math.max(spread, haversine(bounds[0], bounds[i]));
      }
      // A country-level outlier must not zoom the map out to the whole planet
      // and make it look like that outlier is the answer.
      if (spread < 300000) {
        map.fitBounds(bounds, { padding: [40, 40] });
      }
    }
  } else {
    mapEl.innerHTML = '<div class="mapless">Leaflet could not load (offline?). Use the OpenStreetMap links in the candidate list.</div>';
  }
</script>
</body>
</html>
`))
