package ingest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rwcarlsen/goexif/exif"

	"github.com/wiyw/geohunt/internal/sysprobe"
)

// Point is a WGS84 coordinate.
type Point struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}

// Metadata is everything geohunt could learn from a file's embedded tags.
type Metadata struct {
	Source          string            `json:"source"`
	Kind            string            `json:"kind"` // image or video
	Width           int               `json:"width,omitempty"`
	Height          int               `json:"height,omitempty"`
	Duration        float64           `json:"duration,omitempty"`
	CreatedAt       string            `json:"created_at,omitempty"`
	CaptureUTC      string            `json:"capture_utc,omitempty"`
	GPSTimeMismatch bool              `json:"gps_time_mismatch,omitempty"`
	CameraMake      string            `json:"camera_make,omitempty"`
	CameraModel     string            `json:"camera_model,omitempty"`
	Software        string            `json:"software,omitempty"`
	GPS             *Point            `json:"gps,omitempty"`
	LocationRaw     string            `json:"location_raw,omitempty"`
	Subtitles       []string          `json:"subtitles,omitempty"`
	Tags            map[string]string `json:"tags,omitempty"`
	Extraction      []string          `json:"extraction,omitempty"`
	Warnings        []string          `json:"warnings,omitempty"`
}

var imageExtensions = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true,
	".webp": true, ".heic": true, ".heif": true, ".tif": true, ".tiff": true, ".bmp": true,
}

// Extract reads EXIF, container tags and subtitle telemetry from path.
// Every tool is optional; missing tools simply contribute nothing.
func Extract(ctx context.Context, path, workDir string) Metadata {
	meta := Metadata{Source: path, Tags: map[string]string{}}
	if imageExtensions[strings.ToLower(filepath.Ext(path))] {
		meta.Kind = "image"
	} else {
		meta.Kind = "video"
	}

	if _, ok := sysprobe.Look("exiftool"); ok {
		extractExifTool(ctx, path, &meta)
	}
	if _, ok := sysprobe.Look("ffprobe"); ok {
		extractFFProbe(ctx, path, &meta)
	}
	if meta.GPS == nil && meta.Kind == "image" {
		extractGoExif(path, &meta)
	}
	if meta.Kind == "video" {
		extractSubtitles(ctx, path, &meta)
	}
	if meta.GPS == nil && meta.LocationRaw != "" {
		if lat, lng, ok := ParseISO6709(meta.LocationRaw); ok {
			meta.GPS = &Point{Lat: lat, Lng: lng}
		}
	}
	if strings.HasPrefix(meta.CreatedAt, "0000") {
		meta.CreatedAt = ""
	}
	offset := meta.Tags["exiftool:OffsetTimeOriginal"]
	if offset == "" {
		offset = meta.Tags["exiftool:TimeZoneOffset"]
	}
	meta.CaptureUTC = captureUTC(meta.CreatedAt, offset)
	checkGPSTime(&meta)

	if meta.GPS != nil {
		gps := meta.GPS
		if gps.Lat == 0 && gps.Lng == 0 {
			meta.Warnings = append(meta.Warnings, "embedded GPS was 0,0 (Null Island) and was ignored")
			meta.GPS = nil
		} else if gps.Lat < -90 || gps.Lat > 90 || gps.Lng < -180 || gps.Lng > 180 {
			meta.Warnings = append(meta.Warnings, "embedded GPS was out of range and was ignored")
			meta.GPS = nil
		}
	}
	if meta.GPS == nil && meta.Kind == "image" {
		ext := strings.ToLower(filepath.Ext(path))
		if (ext == ".heic" || ext == ".heif") && !containsString(meta.Extraction, "exiftool") {
			meta.Warnings = append(meta.Warnings,
				"HEIC metadata needs exiftool: install it to read GPS from iPhone photos")
		}
	}
	return meta
}

// checkGPSTime compares the GPS fix's own timestamp with the photo time:
// a week-old GPS tag on a fresh photo means the coordinates are stale.
func checkGPSTime(meta *Metadata) {
	if meta.GPS == nil || meta.CreatedAt == "" {
		return
	}
	dateText := meta.Tags["exiftool:GPSDateStamp"]
	if dateText == "" {
		return
	}
	gpsTime, ok := parseGPSStamp(dateText, meta.Tags["exiftool:GPSTimeStamp"])
	if !ok {
		return
	}
	photoTime, ok := parseLocalStamp(meta.CreatedAt)
	if !ok {
		return
	}
	tolerance := 30 * time.Hour
	compare := photoTime
	if meta.CaptureUTC != "" {
		if utc, err := time.Parse(time.RFC3339, meta.CaptureUTC); err == nil {
			tolerance = 10 * time.Minute
			compare = utc
		}
	}
	diff := compare.Sub(gpsTime)
	if diff < 0 {
		diff = -diff
	}
	if diff > tolerance {
		meta.GPSTimeMismatch = true
		meta.Warnings = append(meta.Warnings, fmt.Sprintf(
			"the GPS timestamp (%s UTC) differs from the photo time (%s) by %s - the coordinates may be stale or edited",
			gpsTime.Format("2006-01-02 15:04"), compare.Format("2006-01-02 15:04"), humanDuration(diff)))
	}
}

func humanDuration(d time.Duration) string {
	if d >= 48*time.Hour {
		return fmt.Sprintf("%.1f days", d.Hours()/24)
	}
	if d >= time.Hour {
		return fmt.Sprintf("%.1f h", d.Hours())
	}
	return d.Round(time.Minute).String()
}

func parseGPSStamp(dateText, clockText string) (time.Time, bool) {
	dateText = strings.TrimSpace(dateText)
	if dateText == "" {
		return time.Time{}, false
	}
	clockText = strings.TrimSpace(clockText)
	if clockText == "" {
		clockText = "00:00:00"
	}
	if seconds, err := strconv.ParseFloat(clockText, 64); err == nil {
		clockText = fmt.Sprintf("%02d:%02d:%02d", int(seconds)/3600, (int(seconds)%3600)/60, int(seconds)%60)
	}
	for _, layout := range []string{"2006:01:02 15:04:05", "2006-01-02 15:04:05"} {
		if parsed, err := time.ParseInLocation(layout, dateText+" "+clockText, time.UTC); err == nil {
			return parsed, true
		}
	}
	for _, layout := range []string{"2006:01:02", "2006-01-02"} {
		if parsed, err := time.ParseInLocation(layout, dateText, time.UTC); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

func parseLocalStamp(value string) (time.Time, bool) {
	value = strings.TrimSpace(value)
	for _, layout := range []string{"2006:01:02 15:04:05", "2006-01-02 15:04:05", time.RFC3339, "2006-01-02T15:04:05"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

func containsString(values []string, needle string) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}

// captureUTC returns the capture instant in UTC when the timestamp carries a
// zone (or the camera offset is known), which the solar solver needs.
func captureUTC(created, offset string) string {
	created = strings.TrimSpace(created)
	if created == "" {
		return ""
	}
	if t, err := time.Parse(time.RFC3339Nano, created); err == nil {
		return t.UTC().Format(time.RFC3339)
	}
	offset = strings.TrimSpace(offset)
	if offset == "" {
		return ""
	}
	if seconds, err := strconv.Atoi(offset); err == nil {
		sign := "+"
		if seconds < 0 {
			sign = "-"
			seconds = -seconds
		}
		offset = fmt.Sprintf("%s%02d:%02d", sign, seconds/3600, (seconds%3600)/60)
	}
	for _, layout := range []string{"2006:01:02 15:04:05", "2006-01-02 15:04:05", "2006:01:02 15:04:05.000"} {
		if t, err := time.Parse(layout+" -07:00", created+" "+offset); err == nil {
			return t.UTC().Format(time.RFC3339)
		}
	}
	return ""
}

func extractExifTool(ctx context.Context, path string, meta *Metadata) {
	bin, ok := sysprobe.Look("exiftool")
	if !ok {
		return
	}
	out, err := exec.CommandContext(ctx, bin, "-j", "-n", path).Output()
	if err != nil {
		return
	}
	var records []map[string]any
	if json.Unmarshal(out, &records) != nil || len(records) == 0 {
		return
	}
	rec := records[0]
	meta.Extraction = append(meta.Extraction, "exiftool")

	getString := func(keys ...string) string {
		for _, key := range keys {
			v, ok := rec[key]
			if !ok {
				continue
			}
			switch t := v.(type) {
			case string:
				if strings.TrimSpace(t) != "" {
					return strings.TrimSpace(t)
				}
			case float64:
				return strconv.FormatFloat(t, 'f', -1, 64)
			case bool:
				return strconv.FormatBool(t)
			}
		}
		return ""
	}
	num := func(v any) float64 {
		switch t := v.(type) {
		case float64:
			return t
		case string:
			f, _ := strconv.ParseFloat(strings.TrimSpace(t), 64)
			return f
		}
		return 0
	}

	lat := num(rec["GPSLatitude"])
	lng := num(rec["GPSLongitude"])
	if lat != 0 || lng != 0 {
		if strings.EqualFold(getString("GPSLatitudeRef"), "S") && lat > 0 {
			lat = -lat
		}
		if strings.EqualFold(getString("GPSLongitudeRef"), "W") && lng > 0 {
			lng = -lng
		}
		meta.GPS = &Point{Lat: lat, Lng: lng}
	}
	if meta.GPS == nil {
		for _, key := range []string{
			"GPSCoordinates", "GPSPosition", "LocationInformation", "Location",
			"Keys:GPSCoordinates", "XMP:LocationShown", "QuickTime:GPSCoordinates",
		} {
			if s := getString(key); s != "" {
				if lat, lng, ok := ParseISO6709(s); ok {
					meta.GPS = &Point{Lat: lat, Lng: lng}
					meta.LocationRaw = s
					break
				}
			}
		}
	}
	meta.CameraMake = getString("Make")
	meta.CameraModel = getString("Model")
	meta.Software = getString("Software", "CreatorTool")
	meta.CreatedAt = getString("DateTimeOriginal", "CreateDate", "MediaCreateDate", "CreationDate")
	if w := int(num(rec["ImageWidth"])); w > 0 {
		meta.Width = w
	}
	if h := int(num(rec["ImageHeight"])); h > 0 {
		meta.Height = h
	}
	if d := num(rec["Duration"]); d > 0 && meta.Duration == 0 {
		meta.Duration = d
	}
	for _, key := range []string{"Make", "Model", "Software", "LensModel", "Artist", "OffsetTimeOriginal", "TimeZoneOffset", "GPSDateStamp", "GPSTimeStamp"} {
		if v := getString(key); v != "" {
			meta.Tags["exiftool:"+key] = v
		}
	}
}

func extractFFProbe(ctx context.Context, path string, meta *Metadata) {
	bin, ok := sysprobe.Look("ffprobe")
	if !ok {
		return
	}
	out, err := exec.CommandContext(ctx, bin,
		"-v", "error", "-print_format", "json", "-show_format", "-show_streams", path,
	).Output()
	if err != nil {
		return
	}
	var probe struct {
		Format struct {
			Duration string            `json:"duration"`
			Tags     map[string]string `json:"tags"`
		} `json:"format"`
		Streams []struct {
			CodecType string            `json:"codec_type"`
			Width     int               `json:"width"`
			Height    int               `json:"height"`
			Tags      map[string]string `json:"tags"`
		} `json:"streams"`
	}
	if json.Unmarshal(out, &probe) != nil {
		return
	}
	meta.Extraction = append(meta.Extraction, "ffprobe")
	if d, err := strconv.ParseFloat(probe.Format.Duration, 64); err == nil && d > 0 {
		meta.Duration = d
	}
	for _, stream := range probe.Streams {
		if stream.CodecType == "video" && meta.Width == 0 {
			meta.Width = stream.Width
			meta.Height = stream.Height
		}
		for key, value := range stream.Tags {
			lower := strings.ToLower(key)
			meta.Tags["ffprobe:"+lower] = value
			switch {
			case strings.Contains(lower, "location"), lower == "com.apple.quicktime.location.iso6709":
				if meta.LocationRaw == "" {
					meta.LocationRaw = value
				}
				if meta.GPS == nil {
					if lat, lng, ok := ParseISO6709(value); ok {
						meta.GPS = &Point{Lat: lat, Lng: lng}
					}
				}
			case lower == "creation_time":
				if meta.CreatedAt == "" {
					meta.CreatedAt = value
				}
			}
		}
	}
	for key, value := range probe.Format.Tags {
		lower := strings.ToLower(key)
		meta.Tags["ffprobe:"+lower] = value
		if strings.Contains(lower, "location") && meta.GPS == nil {
			if lat, lng, ok := ParseISO6709(value); ok {
				meta.GPS = &Point{Lat: lat, Lng: lng}
				if meta.LocationRaw == "" {
					meta.LocationRaw = value
				}
			}
		}
		if lower == "creation_time" && meta.CreatedAt == "" {
			meta.CreatedAt = value
		}
	}
}

func extractGoExif(path string, meta *Metadata) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	x, err := exif.Decode(f)
	if err != nil {
		return
	}
	meta.Extraction = append(meta.Extraction, "goexif")
	if lat, lng, err := x.LatLong(); err == nil && (lat != 0 || lng != 0) {
		meta.GPS = &Point{Lat: lat, Lng: lng}
	}
	if t, err := x.DateTime(); err == nil {
		meta.CreatedAt = t.Format(time.RFC3339)
	}
	stringTag := func(name exif.FieldName) string {
		tag, err := x.Get(name)
		if err != nil {
			return ""
		}
		value, err := tag.StringVal()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(value)
	}
	if v := stringTag(exif.Make); v != "" {
		meta.CameraMake = v
	}
	if v := stringTag(exif.Model); v != "" {
		meta.CameraModel = v
	}
	if v := stringTag(exif.Software); v != "" {
		meta.Software = v
	}
}

var srtTag = regexp.MustCompile(`<[^>]+>`)

func extractSubtitles(ctx context.Context, path string, meta *Metadata) {
	bin, ok := sysprobe.Look("ffmpeg")
	if !ok {
		return
	}
	out, err := exec.CommandContext(ctx, bin,
		"-v", "error", "-i", path, "-map", "0:s:0", "-f", "srt", "-",
	).Output()
	if err != nil || len(out) == 0 {
		return
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.Contains(line, "-->") {
			continue
		}
		if _, err := strconv.Atoi(line); err == nil {
			continue
		}
		meta.Subtitles = append(meta.Subtitles, srtTag.ReplaceAllString(line, ""))
	}
	if len(meta.Subtitles) > 0 {
		meta.Extraction = append(meta.Extraction, "ffmpeg-subtitles")
	}
}

var iso6709Re = regexp.MustCompile(`([+-]\d{1,2}(?:\.\d+)?)([+-]\d{1,3}(?:\.\d+)?)(?:[+-]\d+(?:\.\d+)?)?/?`)

// ParseISO6709 extracts latitude and longitude from strings such as
// "+37.7749-122.4194+010/" used by QuickTime/Apple and ExifTool.
func ParseISO6709(s string) (float64, float64, bool) {
	m := iso6709Re.FindStringSubmatch(s)
	if m == nil {
		return 0, 0, false
	}
	lat, err1 := strconv.ParseFloat(m[1], 64)
	lng, err2 := strconv.ParseFloat(m[2], 64)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	if lat < -90 || lat > 90 || lng < -180 || lng > 180 {
		return 0, 0, false
	}
	return lat, lng, true
}

// Summary is a one-line description of the metadata for logs and reports.
func (m Metadata) Summary() string {
	var parts []string
	if m.Kind != "" {
		parts = append(parts, m.Kind)
	}
	if m.Width > 0 && m.Height > 0 {
		parts = append(parts, fmt.Sprintf("%dx%d", m.Width, m.Height))
	}
	if m.Duration > 0 && m.Kind == "video" {
		parts = append(parts, formatDuration(m.Duration))
	}
	if m.GPS != nil {
		parts = append(parts, fmt.Sprintf("GPS %.5f, %.5f", m.GPS.Lat, m.GPS.Lng))
	}
	if m.CreatedAt != "" {
		parts = append(parts, m.CreatedAt)
	}
	if len(m.Subtitles) > 0 {
		parts = append(parts, fmt.Sprintf("%d subtitle lines", len(m.Subtitles)))
	}
	if len(parts) == 0 {
		return "no embedded metadata found"
	}
	return strings.Join(parts, " · ")
}

func formatDuration(seconds float64) string {
	if seconds < 1 {
		return fmt.Sprintf("%.0fms", seconds*1000)
	}
	if seconds < 60 {
		return fmt.Sprintf("%.1fs", seconds)
	}
	minutes := int(seconds) / 60
	return fmt.Sprintf("%dm%02ds", minutes, int(seconds)%60)
}
