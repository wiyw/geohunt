// Package pipeline orchestrates a geolocation scan: ingest, metadata, frames,
// OCR, vision analysis, solvers and the HTML report. Progress is reported
// through a callback so the CLI and the Bubble Tea TUI can share one engine.
package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/wiyw/geohunt/internal/ingest"
	"github.com/wiyw/geohunt/internal/predictor"
	"github.com/wiyw/geohunt/internal/report"
	"github.com/wiyw/geohunt/internal/solvers"
	"github.com/wiyw/geohunt/internal/store"
	"github.com/wiyw/geohunt/internal/sysprobe"
	"github.com/wiyw/geohunt/internal/vision"
)

// Options configures a scan. Inputs may mix local files and URLs; every input
// contributes frames and metadata to one merged result.
type Options struct {
	Inputs        []string
	Offline       bool
	UseOCR        bool
	UseWeather    bool
	UseTachyon    bool
	MaxFrames     int
	MaxDim        int
	Model         string
	OllamaHost    string
	Profile       sysprobe.Profile
	WorkDir       string
	MaxCandidates int
	PredictorCmd  string
	Level         string // max (default), balanced or fast
}

// Event is one progress update. The final event of a Runner has Done=true
// only when emitted by the caller; the runner itself ends at Progress 1.
type Event struct {
	Stage    string  `json:"stage"`
	Message  string  `json:"message"`
	Progress float64 `json:"progress"`
	Done     bool    `json:"done"`
	Err      error   `json:"-"`
	Result   *Result `json:"-"`
}

// Result is everything a scan produced.
type Result struct {
	Input      string                 `json:"input"`
	Inputs     []string               `json:"inputs"`
	Level      string                 `json:"level"`
	Tier       int                    `json:"tier"`
	TierName   string                 `json:"tier_name"`
	Model      string                 `json:"model"`
	StartedAt  time.Time              `json:"started_at"`
	FinishedAt time.Time              `json:"finished_at"`
	Metadata   ingest.Metadata        `json:"metadata"`
	Frames     []ingest.Frame         `json:"frames"`
	Audio      []ingest.AudioAnalysis `json:"audio,omitempty"`
	OCRText    string                 `json:"ocr_text,omitempty"`
	Analysis   vision.Analysis        `json:"analysis"`
	Candidates []solvers.Candidate    `json:"candidates"`
	ReportPath string                 `json:"report_path"`
	Weather    string                 `json:"weather,omitempty"`
	Mirrored   bool                   `json:"mirrored,omitempty"`
	Notes      []string               `json:"notes"`
	WorkDir    string                 `json:"work_dir,omitempty"`
}

// Runner executes one scan.
type Runner struct {
	opts     Options
	progress func(Event)
	st       *store.Store
	pct      float64
}

// normalizeLevel accepts the three effort levels, defaulting to max.
func normalizeLevel(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "balanced":
		return "balanced"
	case "fast":
		return "fast"
	default:
		return "max"
	}
}

func vlmFrameLimit(level string) int {
	switch level {
	case "fast":
		return 1
	case "balanced":
		return 2
	default:
		return 3
	}
}

func useJudge(level string) bool     { return level == "max" }
func secondRefine(level string) bool { return level == "max" }

func overpassPasses(level string) int {
	if level == "fast" {
		return 1
	}
	return 2
}

func nominatimLimit(level string) int {
	switch level {
	case "fast":
		return 2
	case "balanced":
		return 4
	default:
		return 5
	}
}

func tachyonLimit(level string) int {
	switch level {
	case "fast":
		return 4
	case "balanced":
		return 6
	default:
		return 8
	}
}

// New builds a runner. progress may be nil; st may be nil.
func New(opts Options, progress func(Event), st *store.Store) *Runner {
	opts.Level = normalizeLevel(opts.Level)
	if opts.MaxFrames <= 0 {
		opts.MaxFrames = opts.Profile.MaxFrames
		switch opts.Level {
		case "balanced":
			if opts.MaxFrames > 3 {
				opts.MaxFrames = 3
			}
		case "fast":
			if opts.MaxFrames > 2 {
				opts.MaxFrames = 2
			}
		}
	}
	if opts.MaxFrames <= 0 {
		opts.MaxFrames = 3
	}
	if opts.MaxDim <= 0 {
		opts.MaxDim = opts.Profile.MaxDim
	}
	if opts.MaxDim <= 0 {
		opts.MaxDim = 1024
	}
	if opts.Model == "" {
		opts.Model = opts.Profile.DefaultModel
	}
	if opts.MaxCandidates <= 0 {
		opts.MaxCandidates = 8
	}
	if progress == nil {
		progress = func(Event) {}
	}
	return &Runner{opts: opts, progress: progress, st: st}
}

func (r *Runner) emit(stage, message string, pct float64) {
	if r.pct > 0 && pct < r.pct {
		pct = r.pct
	}
	r.pct = pct
	r.progress(Event{Stage: stage, Message: message, Progress: pct})
}

// Run performs the scan.
func (r *Runner) Run(ctx context.Context) (res *Result, err error) {
	if len(r.opts.Inputs) == 0 {
		return nil, fmt.Errorf("no input given")
	}
	level := normalizeLevel(r.opts.Level)
	res = &Result{
		Input:     strings.Join(r.opts.Inputs, ", "),
		Inputs:    append([]string{}, r.opts.Inputs...),
		Level:     level,
		StartedAt: time.Now(),
		Model:     r.opts.Model,
		Tier:      r.opts.Profile.Tier,
		TierName:  r.opts.Profile.TierName,
		Notes:     []string{},
	}
	defer func() {
		res.FinishedAt = time.Now()
	}()

	r.emit("probe", fmt.Sprintf("tier %d (%s), %d GB RAM, %s/%s, level %s",
		res.Tier, res.TierName, r.opts.Profile.RAMGB, r.opts.Profile.OS, r.opts.Profile.Arch, level), 0.02)

	workDir := r.opts.WorkDir
	cleanup := false
	if workDir == "" {
		workDir, err = os.MkdirTemp("", "geohunt-*")
		if err != nil {
			return res, err
		}
		cleanup = os.Getenv("GEOHUNT_KEEP_WORK") == ""
	}
	if cleanup {
		defer os.RemoveAll(workDir)
	} else {
		res.WorkDir = workDir
	}

	r.emit("ingest", fmt.Sprintf("resolving %d input(s)", len(r.opts.Inputs)), 0.05)
	var mediaPaths []string
	var metas []ingest.Metadata
	for index, input := range r.opts.Inputs {
		mediaPath := input
		if ingest.IsURL(input) {
			if r.opts.Offline {
				return res, fmt.Errorf("offline mode cannot download URLs")
			}
			subdir := filepath.Join(workDir, fmt.Sprintf("url-%02d", index))
			if err := os.MkdirAll(subdir, 0o755); err != nil {
				return res, err
			}
			downloaded, dlErr := ingest.Download(ctx, input, subdir, func(msg string) {
				r.emit("ingest", msg, 0.07)
			})
			if dlErr != nil {
				return res, dlErr
			}
			mediaPath = downloaded.MediaPath
			if downloaded.Title != "" {
				res.Notes = append(res.Notes, "downloaded: "+downloaded.Title)
			}
		} else if _, statErr := os.Stat(mediaPath); statErr != nil {
			return res, fmt.Errorf("input not found: %s", mediaPath)
		}
		meta := ingest.Extract(ctx, mediaPath, workDir)
		mediaPaths = append(mediaPaths, mediaPath)
		metas = append(metas, meta)
		r.emit("ingest", fmt.Sprintf("%d/%d media ready: %s", index+1, len(r.opts.Inputs), filepath.Base(mediaPath)), 0.10)
	}

	meta := mergeMetadata(metas)
	res.Metadata = meta
	if len(metas) > 1 {
		res.Notes = append(res.Notes, fmt.Sprintf("combined %d media files into one analysis", len(metas)))
	}
	if meta.GPS != nil {
		res.Notes = append(res.Notes, fmt.Sprintf("embedded GPS: %.5f, %.5f", meta.GPS.Lat, meta.GPS.Lng))
	}
	if len(meta.Subtitles) > 0 {
		res.Notes = append(res.Notes, fmt.Sprintf("%d subtitle lines available", len(meta.Subtitles)))
	}
	res.Notes = append(res.Notes, meta.Warnings...)
	r.emit("metadata", meta.Summary(), 0.18)

	r.emit("frames", "extracting frames", 0.20)
	perInputFrames := r.opts.MaxFrames / len(mediaPaths)
	if perInputFrames < 1 {
		perInputFrames = 1
	}
	var frames []ingest.Frame
	for index, mediaPath := range mediaPaths {
		extracted, frameErr := ingest.ExtractFrames(ctx, mediaPath, metas[index], ingest.FrameOptions{
			OutDir:    filepath.Join(workDir, fmt.Sprintf("frames-%02d", index)),
			MaxFrames: perInputFrames,
			MaxDim:    r.opts.MaxDim,
			Tile:      r.opts.Profile.Tier == 1 && r.opts.Profile.Has("vips"),
		}, func(msg string) {
			r.emit("frames", msg, 0.27)
		})
		if frameErr != nil {
			res.Notes = append(res.Notes, "frame extraction failed for "+filepath.Base(mediaPath)+": "+frameErr.Error())
			continue
		}
		frames = append(frames, extracted...)
	}
	if len(frames) == 0 {
		r.emit("frames", "frame extraction failed; continuing with metadata only", 0.30)
	} else {
		res.Frames = frames
		r.emit("frames", fmt.Sprintf("%d frame(s) prepared", len(frames)), 0.30)
	}

	for index, mediaPath := range mediaPaths {
		if metas[index].Kind != "video" {
			continue
		}
		r.emit("audio", "analyzing the audio track (Doppler shift)", 0.31)
		audio := ingest.AnalyzeAudio(ctx, mediaPath)
		if audio.Analyzed {
			res.Audio = append(res.Audio, audio)
			if audio.Doppler != nil {
				r.emit("audio", fmt.Sprintf("Doppler: tonal source %s at ~%.0f km/h",
					audio.Doppler.Direction, audio.Doppler.SpeedKmh), 0.31)
			} else {
				r.emit("audio", "no consistent Doppler shift detected", 0.31)
			}
		}
	}

	if len(frames) > 0 && vision.OCRAvailable() {
		sharpest := frames[0]
		for _, frame := range frames[1:] {
			if frame.Sharpness > sharpest.Sharpness {
				sharpest = frame
			}
		}
		if mirrored, original, flipped := ingest.MirrorCheck(ctx, sharpest.Path); mirrored {
			res.Mirrored = true
			res.Notes = append(res.Notes, fmt.Sprintf(
				"the image appears mirrored (OCR confidence %.0f flipped vs %.0f): it was un-mirrored before analysis",
				flipped, original))
			for i := range frames {
				if unmirrored, err := ingest.FlipFrame(frames[i].Path); err == nil {
					frames[i].Path = unmirrored
				}
				for j := range frames[i].OCRPaths {
					if unmirrored, err := ingest.FlipFrame(frames[i].OCRPaths[j]); err == nil {
						frames[i].OCRPaths[j] = unmirrored
					}
				}
			}
			res.Frames = frames
		}
	}

	if r.opts.UseOCR && len(frames) > 0 {
		if vision.OCRAvailable() {
			var primary, tiles []string
			read := func(path string) string {
				text, err := vision.OCR(ctx, path)
				if err != nil {
					return ""
				}
				return strings.TrimSpace(text)
			}
			for i, frame := range frames {
				for _, variant := range ingest.PrepareOCRVariants(frame.Path, workDir) {
					if text := read(variant); text != "" {
						primary = append(primary, text)
					}
				}
				for _, tile := range frame.OCRPaths {
					if text := read(tile); text != "" {
						tiles = append(tiles, text)
					}
				}
				r.emit("ocr", fmt.Sprintf("OCR frame %d/%d", i+1, len(frames)),
					0.32+0.10*float64(i+1)/float64(len(frames)))
			}
			// Tiles are only worth their noise when the full frame had
			// almost nothing to read.
			if letterCount(strings.Join(primary, "")) < 12 {
				primary = append(primary, tiles...)
			}
			res.OCRText = mergeOCRTexts(primary)
		} else {
			res.Notes = append(res.Notes, "tesseract not installed: OCR skipped")
		}
	}

	client := vision.New(r.opts.OllamaHost, r.opts.Model)
	vlmOK := false
	if r.opts.Offline {
		res.Notes = append(res.Notes, "offline mode: vision model disabled")
	} else {
		pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		pingErr := client.Ping(pingCtx)
		cancel()
		if pingErr == nil {
			vlmOK = true
		} else {
			res.Notes = append(res.Notes, fmt.Sprintf("vision model unavailable at %s: %v", client.Host, pingErr))
			res.Notes = append(res.Notes, "start Ollama (ollama serve) or pass --ollama-host, or rely on OCR + metadata")
		}
	}
	if vlmOK && len(frames) > 0 {
		visionFrames := append([]ingest.Frame{}, frames...)
		sort.SliceStable(visionFrames, func(i, j int) bool { return visionFrames[i].Sharpness > visionFrames[j].Sharpness })
		maxImages := len(visionFrames)
		if limit := vlmFrameLimit(level); maxImages > limit {
			maxImages = limit
		}
		var merged vision.Analysis
		var raw []string
		countryTally := map[string]int{}
		codeTally := map[string]int{}
		cityTally := map[string]int{}
		for i := 0; i < maxImages; i++ {
			extra := ""
			if res.OCRText != "" {
				extra = "OCR text from the media (may contain noise):\n" + truncate(res.OCRText, 2000)
			}
			analysis, _, analyzeErr := client.Analyze(ctx, visionFrames[i].Path, extra)
			if analyzeErr != nil {
				res.Notes = append(res.Notes, "VLM frame error: "+analyzeErr.Error())
				continue
			}
			mergeAnalysis(&merged, analysis)
			if v := strings.TrimSpace(analysis.CountryGuess); v != "" {
				countryTally[v]++
			}
			if v := strings.ToUpper(strings.TrimSpace(analysis.CountryCode)); len(v) == 2 {
				codeTally[v]++
			}
			if v := strings.TrimSpace(analysis.CityGuess); v != "" {
				cityTally[v]++
			}
			raw = append(raw, fmt.Sprintf("frame %d: %s", i+1, analysis.Description))
			r.emit("vlm", fmt.Sprintf("analyzed frame %d/%d with %s", i+1, maxImages, r.opts.Model),
				0.40+0.28*float64(i+1)/float64(maxImages))
		}
		if v := mostCommon(countryTally); v != "" {
			merged.CountryGuess = v
		}
		if v := mostCommon(codeTally); v != "" {
			merged.CountryCode = v
		}
		if v := mostCommon(cityTally); v != "" {
			merged.CityGuess = v
		}
		merged.Raw = strings.Join(raw, "\n")
		res.Analysis = merged
	}

	r.emit("solve", "geolocating candidates", 0.70)
	osm := solvers.NewOSM(r.st, r.opts.Offline)
	var candidates []solvers.Candidate

	if r.opts.PredictorCmd != "" && len(frames) > 0 {
		ml, mlErr := predictor.FromCommand(r.opts.PredictorCmd)
		if mlErr != nil {
			res.Notes = append(res.Notes, "local ML predictor: "+mlErr.Error())
		} else {
			r.emit("ml", "running "+ml.String(), 0.31)
			limit := len(frames)
			if limit > 2 {
				limit = 2
			}
			for i := 0; i < limit; i++ {
				predictions, predictErr := ml.Predict(ctx, frames[i].Path)
				if predictErr != nil {
					res.Notes = append(res.Notes, "local ML predictor: "+predictErr.Error())
					break
				}
				ranked := predictions
				if len(ranked) > 5 {
					ranked = ranked[:5]
				}
				for rank, prediction := range ranked {
					confidence := 0.55 - 0.08*float64(rank)
					if confidence < 0.2 {
						confidence = 0.2
					}
					label := strings.TrimSpace(prediction.Label)
					if label == "" {
						label = "local ML model"
					}
					candidates = append(candidates, solvers.Candidate{
						Source:       "ml",
						Name:         fmt.Sprintf("%s prediction %d", label, rank+1),
						Lat:          prediction.Lat,
						Lng:          prediction.Lng,
						Confidence:   confidence,
						RadiusMeters: 100000 * float64(rank+1),
						Reasoning:    fmt.Sprintf("local ML model score %.4f", prediction.Confidence),
					})
				}
				r.emit("ml", fmt.Sprintf("model predicted %d place(s) from frame %d", len(predictions), i+1), 0.31)
			}
		}
	}

	var textParts []string
	if res.OCRText != "" {
		textParts = append(textParts, res.OCRText)
	}
	if len(res.Analysis.VisibleText) > 0 {
		textParts = append(textParts, strings.Join(res.Analysis.VisibleText, " "))
	}
	if len(meta.Subtitles) > 0 {
		textParts = append(textParts, strings.Join(meta.Subtitles, " "))
	}
	clueText := append([]string{}, textParts...)
	clueText = append(clueText, res.Analysis.Description)
	clueText = append(clueText, res.Analysis.Clues...)
	clueText = append(clueText, res.Analysis.CountryGuess, res.Analysis.CityGuess)
	textClues := solvers.TextClueCandidates(strings.Join(clueText, "\n"))

	if meta.GPS != nil {
		gps := meta.GPS
		candidate := solvers.Candidate{
			Source:       "metadata",
			Name:         "Embedded GPS",
			Lat:          gps.Lat,
			Lng:          gps.Lng,
			Confidence:   0.98,
			RadiusMeters: 15,
			Reasoning:    "EXIF/container GPS coordinates",
		}
		gpsCountry := ""
		if !r.opts.Offline {
			revCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
			if place, revErr := osm.Reverse(revCtx, gps.Lat, gps.Lng); revErr == nil {
				if place.DisplayName != "" {
					candidate.Name = place.DisplayName
				}
				candidate.Country = place.Address["country"]
				candidate.Region = firstNonEmpty(place.Address["state"], place.Address["city"])
				gpsCountry = strings.ToUpper(strings.TrimSpace(place.Address["country_code"]))
			}
			cancel()
		}
		if r.opts.UseTachyon {
			tachyon := solvers.NewTachyon()
			if tachyon.Available(ctx) {
				if place, revErr := tachyon.Reverse(ctx, gps.Lat, gps.Lng); revErr == nil {
					if label := place.Label(); label != "" {
						candidate.Reasoning += " · Tachyon: " + label
						if candidate.Country == "" {
							candidate.Country = place.Country
						}
						if gpsCountry == "" {
							gpsCountry = place.CountryCode
						}
					}
				}
			}
		}
		if meta.GPSTimeMismatch {
			candidate.Confidence = 0.80
			candidate.Reasoning += " · the GPS timestamp does not match the photo time"
		}
		if gpsCountry == "" {
			candidate.Reasoning += " · the embedded GPS did not resolve to a country; it may be in open water or invalid"
		} else if conflict := gpsConflict(gpsCountry, res.Analysis.CountryCode, textClues); conflict != "" {
			candidate.Confidence = 0.90
			candidate.Reasoning += " · " + conflict
			res.Notes = append(res.Notes, conflict)
		}
		candidates = append(candidates, candidate)

		if !r.opts.Offline && level != "fast" {
			var names []string
			if specific := strings.TrimSpace(res.Analysis.SpecificPlace); specific != "" {
				names = append(names, specific)
			}
			names = append(names, res.Analysis.Landmarks...)
			names = append(names, res.Analysis.CandidatePlaces...)
			names = dedupeStrings(names)
			if len(names) > 2 {
				names = names[:2]
			}
			confirmed := false
			for _, name := range names {
				places, err := osm.SearchNear(ctx, name, gps.Lat, gps.Lng, 0.3, 2)
				if err != nil {
					continue
				}
				for _, place := range places {
					near, ok := solvers.PlaceCandidate(place, "Found near the embedded GPS")
					if !ok {
						continue
					}
					distance := distanceMeters(gps.Lat, gps.Lng, near.Lat, near.Lng)
					near.Confidence = math.Min(0.72, near.Confidence+0.12)
					near.Reasoning = fmt.Sprintf("%q matched %.0f km from the embedded GPS", name, distance/1000)
					candidates = append(candidates, near)
					if distance < 10000 {
						confirmed = true
					}
				}
			}
			if confirmed {
				for i := range candidates {
					if candidates[i].Source == "metadata" {
						candidates[i].Confidence = 0.99
						candidates[i].Reasoning += " · a place name from the scene matches nearby"
					}
				}
			}
		}
	}

	if len(textParts) > 0 {
		regionHint := ""
		if code := strings.ToUpper(strings.TrimSpace(res.Analysis.CountryCode)); len(code) == 2 {
			regionHint = code
		} else if res.Analysis.CountryGuess != "" {
			if centroid, ok := solvers.CountryCentroid(res.Analysis.CountryGuess); ok {
				regionHint = centroid.Code
			}
		}
		phones := solvers.PhoneCandidatesInRegion(strings.Join(textParts, "\n"), regionHint)
		candidates = append(candidates, phones...)
	}

	candidates = append(candidates, textClues...)

	if !r.opts.Offline {
		var queries []string
		addQuery := func(q string) {
			if q = strings.TrimSpace(q); q != "" {
				queries = append(queries, q)
			}
		}
		specific := strings.TrimSpace(res.Analysis.SpecificPlace)
		city := strings.TrimSpace(res.Analysis.CityGuess)
		countryName := strings.TrimSpace(res.Analysis.CountryGuess)
		if specific != "" {
			if city != "" {
				addQuery(specific + ", " + city)
			}
			if countryName != "" {
				addQuery(specific + ", " + countryName)
			}
			addQuery(specific)
		}
		for _, candidatePlace := range res.Analysis.CandidatePlaces {
			addQuery(candidatePlace)
		}
		for _, phoneHint := range solvers.PhoneGeocodingHints(strings.Join(textParts, "\n")) {
			addQuery(phoneHint)
		}
		for _, landmark := range res.Analysis.Landmarks {
			if city != "" {
				addQuery(landmark + ", " + city)
			}
			if countryName != "" {
				addQuery(landmark + ", " + countryName)
			}
			addQuery(landmark)
		}
		if city != "" {
			addQuery(city)
		}
		for _, q := range res.Analysis.SearchQueries {
			addQuery(q)
		}
		if len(queries) == 0 && countryName != "" {
			addQuery(countryName)
		}
		ocrSource := res.OCRText
		if len(res.Analysis.VisibleText) > 0 {
			ocrSource = strings.Join(res.Analysis.VisibleText, "\n") + "\n" + ocrSource
		}
		if len(res.Analysis.Landmarks) == 0 && strings.TrimSpace(res.Analysis.Description) == "" {
			// No vision model: let sign-like OCR lines drive the geocoders.
			queries = dedupeStrings(append(queries, solvers.OCRLooseQueries(ocrSource, city, countryName)...))
		}
		queries = dedupeStrings(queries)

		nominatimQueries := queries
		if limit := nominatimLimit(level); len(nominatimQueries) > limit {
			nominatimQueries = nominatimQueries[:limit]
		}
		if len(nominatimQueries) > 0 {
			r.emit("solve", fmt.Sprintf("Nominatim: %d quer(ies)", len(nominatimQueries)), 0.74)
			candidates = append(candidates, osm.PlaceCandidates(ctx, nominatimQueries, 3)...)
		}
		if level != "fast" && specific != "" && city != "" {
			if places, err := osm.SearchStructured(ctx, specific, city, countryName, 3); err == nil {
				for _, place := range places {
					if candidate, ok := solvers.PlaceCandidate(place, "Nominatim street"); ok {
						candidates = append(candidates, candidate)
					}
				}
			}
		}
		if r.opts.UseTachyon {
			tachyon := solvers.NewTachyon()
			if tachyon.Available(ctx) {
				tachyonQueries := append([]string{}, queries...)
				tachyonQueries = append(tachyonQueries, solvers.OCRPlaceQueries(ocrSource, city, countryName)...)
				tachyonQueries = dedupeStrings(tachyonQueries)
				if limit := tachyonLimit(level); len(tachyonQueries) > limit {
					tachyonQueries = tachyonQueries[:limit]
				}
				if len(tachyonQueries) > 0 {
					biasLat, biasLng := 0.0, 0.0
					if meta.GPS != nil {
						biasLat, biasLng = meta.GPS.Lat, meta.GPS.Lng
					}
					r.emit("solve", fmt.Sprintf("Tachyon: %d quer(ies)", len(tachyonQueries)), 0.76)
					candidates = append(candidates, solvers.TachyonCandidates(ctx, tachyon, tachyonQueries, biasLat, biasLng)...)
				}
			}
		}
	}

	var anchor *solvers.Candidate
	if meta.GPS != nil {
		anchor = &solvers.Candidate{Lat: meta.GPS.Lat, Lng: meta.GPS.Lng}
	} else {
		best := bestCandidate(candidates)
		anchor = best
		countryHint := res.Analysis.CountryCode
		if countryHint == "" {
			countryHint = res.Analysis.CountryGuess
		}
		if anchor == nil && countryHint != "" {
			if centroid, ok := solvers.CountryCentroid(countryHint); ok {
				anchor = &solvers.Candidate{Lat: centroid.Lat, Lng: centroid.Lng}
			}
		}
	}

	nameHints := append([]string{}, res.Analysis.Landmarks...)
	if specific := strings.TrimSpace(res.Analysis.SpecificPlace); specific != "" {
		nameHints = append(nameHints, specific)
	}

	if anchor != nil && !r.opts.Offline {
		clueText := append([]string{}, res.Analysis.Clues...)
		clueText = append(clueText, res.Analysis.Landmarks...)
		clueText = append(clueText, res.OCRText)
		tags := solvers.TagsFromClues(clueText)
		radius := 150
		if anchor.RadiusMeters >= 5000 {
			radius = 1500
		}
		r.emit("solve", fmt.Sprintf("Overpass pass 1: %d tag filter(s) around %.4f, %.4f",
			len(tags), anchor.Lat, anchor.Lng), 0.78)
		pass1, overpassErr := osm.OverpassAround(ctx, anchor.Lat, anchor.Lng, radius, tags, nameHints, 300)
		if overpassErr != nil {
			res.Notes = append(res.Notes, "Overpass pass 1 failed: "+overpassErr.Error())
		}
		candidates = append(candidates, pass1...)
		strong := false
		for _, c := range pass1 {
			if c.Confidence >= 0.60 {
				strong = true
				break
			}
		}
		if !strong && overpassPasses(level) > 1 {
			relaxed := radius * 5
			if relaxed > 5000 {
				relaxed = 5000
			}
			r.emit("solve", fmt.Sprintf("Overpass pass 2 (relaxed): widening to %d m", relaxed), 0.82)
			pass2, overpassErr := osm.OverpassAround(ctx, anchor.Lat, anchor.Lng, relaxed, tags, nil, 300)
			if overpassErr != nil {
				res.Notes = append(res.Notes, "Overpass pass 2 failed: "+overpassErr.Error())
			}
			for i := range pass2 {
				pass2[i].Confidence *= 0.75
			}
			candidates = append(candidates, pass2...)
		}
	}

	if r.opts.UseWeather && !r.opts.Offline {
		var lat, lng float64
		haveAnchor := false
		if meta.GPS != nil {
			lat, lng, haveAnchor = meta.GPS.Lat, meta.GPS.Lng, true
		} else if len(candidates) > 0 {
			lat, lng, haveAnchor = candidates[0].Lat, candidates[0].Lng, true
		}
		if haveAnchor {
			date := guessDate(meta.CreatedAt)
			check, weatherErr := solvers.CheckWeather(ctx, &http.Client{Timeout: 12 * time.Second},
				lat, lng, date, res.Analysis.Description)
			if weatherErr != nil {
				res.Notes = append(res.Notes, "Open-Meteo check skipped: "+weatherErr.Error())
			} else if check != nil {
				res.Weather = check.Summary
				if check.Note != "" {
					res.Notes = append(res.Notes, "Open-Meteo: "+check.Note)
				}
			}
		}
	}

	if !r.opts.Offline {
		candidates = append(candidates, r.refine(ctx, osm, candidates, res.Analysis, 0.86)...)
	}
	res.Candidates = rankCandidates(candidates, 0)
	res.Candidates = applyOrientationHints(res.Candidates, res.Analysis, res.Mirrored)
	res.Candidates = applySolarHints(res.Candidates, res.Analysis, meta, res.Mirrored)
	sortCandidates(res.Candidates)
	if len(res.Candidates) > r.opts.MaxCandidates {
		res.Candidates = res.Candidates[:r.opts.MaxCandidates]
	}
	r.emit("solve", fmt.Sprintf("%d candidate(s) ranked", len(res.Candidates)), 0.90)

	if vlmOK && useJudge(level) && len(res.Candidates) >= 2 && len(frames) > 0 {
		summaries := make([]string, 0, 6)
		for i, candidate := range res.Candidates {
			if i >= 6 {
				break
			}
			summary := candidate.Name
			if candidate.Country != "" {
				summary += ", " + candidate.Country
			}
			if candidate.Region != "" {
				summary += " (" + candidate.Region + ")"
			}
			summary += " - " + solvers.FormatRadius(candidate.RadiusMeters)
			summaries = append(summaries, summary)
		}
		sharpest := frames[0]
		for _, frame := range frames[1:] {
			if frame.Sharpness > sharpest.Sharpness {
				sharpest = frame
			}
		}
		ranking, verdict, rankErr := client.Rank(ctx, sharpest.Path, res.Analysis.Description, summaries)
		if rankErr == nil && len(ranking) > 0 {
			for position, index := range ranking {
				if index < 0 || index >= len(res.Candidates) {
					continue
				}
				switch {
				case position == 0:
					res.Candidates[index].Confidence = math.Min(0.99, res.Candidates[index].Confidence+0.05)
				case position == len(ranking)-1 && position > 0:
					res.Candidates[index].Confidence = math.Max(0.05, res.Candidates[index].Confidence-0.03)
				}
			}
			if verdict != "" {
				top := &res.Candidates[ranking[0]]
				top.Reasoning = mergeReason(*top, solvers.Candidate{Reasoning: "model verdict: " + verdict})
			}
			sortCandidates(res.Candidates)
			r.emit("judge", "vision model re-ranked the candidates", 0.93)
		}
	}

	if secondRefine(level) && !r.opts.Offline && len(res.Candidates) > 0 {
		second := r.refine(ctx, osm, res.Candidates, res.Analysis, 0.94)
		if len(second) > 0 {
			res.Candidates = rankCandidates(append(res.Candidates, second...), r.opts.MaxCandidates)
		}
	}

	reportPath := filepath.Join(ReportDir(), fmt.Sprintf("geohunt-%s.html", time.Now().Format("20060102-150405")))
	data := report.Data{
		Input:           res.Input,
		GeneratedAt:     time.Now(),
		Tier:            res.Tier,
		TierName:        res.TierName,
		Model:           res.Model,
		Description:     res.Analysis.Description,
		CountryGuess:    res.Analysis.CountryGuess,
		CityGuess:       res.Analysis.CityGuess,
		Landmarks:       res.Analysis.Landmarks,
		OCRText:         res.OCRText,
		Weather:         res.Weather,
		Notes:           res.Notes,
		MetadataSummary: meta.Summary(),
	}
	for _, audio := range res.Audio {
		finding := report.AudioFinding{
			Duration: fmt.Sprintf("%.1f s", audio.Duration),
			PeakHz:   fmt.Sprintf("%.0f Hz", audio.PeakHz),
			Notes:    audio.Notes,
		}
		if audio.Doppler != nil {
			finding.Doppler = fmt.Sprintf("%s: %.1f Hz -> %.1f Hz over %.1f s -> ~%.1f m/s (%.0f km/h)",
				audio.Doppler.Direction, audio.Doppler.StartHz, audio.Doppler.EndHz,
				audio.Doppler.Seconds, audio.Doppler.SpeedMps, audio.Doppler.SpeedKmh)
		}
		data.Audio = append(data.Audio, finding)
	}
	for _, c := range res.Candidates {
		data.Candidates = append(data.Candidates, report.Candidate{
			Name: c.Name, Country: c.Country, Region: c.Region, Source: c.Source,
			Lat: c.Lat, Lng: c.Lng, Confidence: c.Confidence,
			RadiusMeters: c.RadiusMeters, Reasoning: c.Reasoning,
		})
	}
	if reportErr := report.Generate(reportPath, data); reportErr != nil {
		res.Notes = append(res.Notes, "report generation failed: "+reportErr.Error())
		reportPath = ""
	}
	res.ReportPath = reportPath
	r.emit("report", "map written to "+reportPath, 0.97)

	if r.st != nil {
		var top string
		var topLat, topLng float64
		if len(res.Candidates) > 0 {
			top = res.Candidates[0].Name
			topLat = res.Candidates[0].Lat
			topLng = res.Candidates[0].Lng
		}
		candidatesJSON, _ := json.Marshal(res.Candidates)
		_, _ = r.st.SaveScan(store.ScanRecord{
			Input:          res.Input,
			StartedAt:      res.StartedAt,
			FinishedAt:     time.Now(),
			Tier:           res.Tier,
			Model:          res.Model,
			CandidateCount: len(res.Candidates),
			TopCandidate:   top,
			TopLat:         topLat,
			TopLng:         topLng,
			ReportPath:     reportPath,
			CandidatesJSON: string(candidatesJSON),
		})
	}

	r.emit("done", fmt.Sprintf("scan complete: %d candidate(s)", len(res.Candidates)), 1.0)
	return res, nil
}

// applyOrientationHints nudges candidates using two weak but race-free visual
// clues: the driving side and which hemisphere the shadows imply.
func applyOrientationHints(candidates []solvers.Candidate, analysis vision.Analysis, mirrored bool) []solvers.Candidate {
	driving := strings.ToLower(strings.TrimSpace(analysis.DrivingSide))
	if driving != "left" && driving != "right" || mirrored {
		driving = ""
	}
	hemisphere := hemisphereFromShadow(analysis.ShadowDirection)
	if driving == "" && hemisphere == "" {
		return candidates
	}
	for i := range candidates {
		candidate := &candidates[i]
		if candidate.Country == "" {
			continue
		}
		centroid, ok := solvers.CountryCentroid(candidate.Country)
		if !ok {
			continue
		}
		delta := 0.0
		var reasons []string
		if driving != "" {
			if side, known := solvers.DrivingSide(centroid.Code); known {
				if side == driving {
					delta += 0.05
					reasons = append(reasons, side+"-hand traffic matches")
				} else {
					delta -= 0.08
					reasons = append(reasons, side+"-hand traffic conflicts")
				}
			}
		}
		if hemisphere != "" && candidate.Lat != 0 {
			candidateHemisphere := "northern"
			if candidate.Lat < 0 {
				candidateHemisphere = "southern"
			}
			if candidateHemisphere == hemisphere {
				delta += 0.03
				reasons = append(reasons, hemisphere+" hemisphere matches the shadows")
			} else {
				delta -= 0.05
				reasons = append(reasons, hemisphere+" hemisphere conflicts with the shadows")
			}
		}
		if delta == 0 {
			continue
		}
		candidate.Confidence = math.Max(0.05, math.Min(0.99, candidate.Confidence+delta))
		if len(reasons) > 0 {
			candidate.Reasoning = strings.TrimSpace(candidate.Reasoning + " · " + strings.Join(reasons, " · "))
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].Confidence > candidates[j].Confidence })
	return candidates
}

// hemisphereFromShadow reads a compass direction like "north-east" or "SW".
// Noon shadows point north in the northern hemisphere and south in the
// southern, so the north/south component is a weak hemisphere hint.
func hemisphereFromShadow(direction string) string {
	fields := strings.FieldsFunc(strings.ToLower(direction), func(r rune) bool {
		return r == ' ' || r == '-' || r == ',' || r == '/' || r == '(' || r == ')'
	})
	hasNorth, hasSouth := false, false
	for _, field := range fields {
		switch field {
		case "north", "n", "ne", "nw", "nne", "nnw", "northeast", "northwest":
			hasNorth = true
		case "south", "s", "se", "sw", "sse", "ssw", "southeast", "southwest":
			hasSouth = true
		}
	}
	switch {
	case hasNorth && !hasSouth:
		return "northern"
	case hasSouth && !hasNorth:
		return "southern"
	}
	return ""
}

// applySolarHints uses sun geometry: with a capture instant and a shadow
// direction (plus a rough elevation) the sun's position at a candidate either
// matches the scene or rules it out.
func applySolarHints(candidates []solvers.Candidate, analysis vision.Analysis, meta ingest.Metadata, mirrored bool) []solvers.Candidate {
	shadowAzimuth, hasShadow := solvers.CompassAzimuth(analysis.ShadowDirection)
	if !hasShadow {
		return candidates
	}
	if mirrored {
		// A horizontal mirror swaps east and west.
		shadowAzimuth = math.Mod(360-shadowAzimuth, 360)
	}
	elevation, hasElevation := solarElevationCue(analysis.SunElevation)
	instant, hasInstant := captureInstant(meta)
	if !hasInstant {
		if local, ok := captureLocal(meta.CreatedAt); ok {
			for i := range candidates {
				offset := time.Duration(math.Round(candidates[i].Lng/15)) * time.Hour
				utc := local.Add(-offset)
				var delta float64
				var reason string
				if hasElevation {
					delta, reason = solvers.SolarConsistency(candidates[i].Lat, candidates[i].Lng, utc, elevation, shadowAzimuth)
				} else {
					delta, reason = solvers.AzimuthConsistency(candidates[i].Lat, candidates[i].Lng, utc, shadowAzimuth)
				}
				if delta == 0 {
					continue
				}
				candidates[i].Confidence = math.Max(0.05, math.Min(0.99, candidates[i].Confidence+delta))
				if reason != "" {
					candidates[i].Reasoning = strings.TrimSpace(candidates[i].Reasoning + " · local clock: " + reason)
				}
			}
			return candidates
		}
		date, hasDate := captureDate(meta.CreatedAt)
		if !hasDate || !hasElevation {
			return candidates
		}
		for i := range candidates {
			maxElevation := solvers.MaxSolarElevation(candidates[i].Lat, date)
			if maxElevation+8 < elevation {
				candidates[i].Confidence = math.Max(0.05, candidates[i].Confidence-0.05)
				candidates[i].Reasoning = strings.TrimSpace(candidates[i].Reasoning +
					fmt.Sprintf(" · the sun cannot reach %.0f° at this latitude on that date (max %.0f°)", elevation, maxElevation))
			}
		}
		return candidates
	}

	for i := range candidates {
		var delta float64
		var reason string
		if hasElevation {
			delta, reason = solvers.SolarConsistency(candidates[i].Lat, candidates[i].Lng, instant, elevation, shadowAzimuth)
		} else {
			delta, reason = solvers.AzimuthConsistency(candidates[i].Lat, candidates[i].Lng, instant, shadowAzimuth)
		}
		if delta == 0 {
			continue
		}
		candidates[i].Confidence = math.Max(0.05, math.Min(0.99, candidates[i].Confidence+delta))
		if reason != "" {
			candidates[i].Reasoning = strings.TrimSpace(candidates[i].Reasoning + " · " + reason)
		}
	}
	if len(candidates) == 0 && hasElevation {
		ring := solvers.SolarRing(instant, elevation, shadowAzimuth, 30)
		if len(ring) > 3 {
			ring = []solvers.Candidate{ring[0], ring[len(ring)/2], ring[len(ring)-1]}
		}
		candidates = append(candidates, ring...)
	}
	return candidates
}

func solarElevationCue(cue string) (float64, bool) {
	switch strings.ToLower(strings.TrimSpace(cue)) {
	case "low":
		return 15, true
	case "medium", "mid", "moderate":
		return 45, true
	case "high":
		return 70, true
	}
	return 0, false
}

func captureInstant(meta ingest.Metadata) (time.Time, bool) {
	if meta.CaptureUTC != "" {
		if t, err := time.Parse(time.RFC3339, meta.CaptureUTC); err == nil {
			return t, true
		}
	}
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(meta.CreatedAt)); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// captureLocal parses a timestamp without a zone (the camera's local clock).
func captureLocal(created string) (time.Time, bool) {
	created = strings.TrimSpace(created)
	for _, layout := range []string{"2006:01:02 15:04:05", "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, created); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func captureDate(created string) (time.Time, bool) {
	created = strings.TrimSpace(created)
	for _, layout := range []string{"2006:01:02 15:04:05", "2006:01:02", time.RFC3339, "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, created); err == nil {
			return t, true
		}
	}
	if len(created) >= 10 && created[4] == '-' && created[7] == '-' {
		if t, err := time.Parse("2006-01-02", created[:10]); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// gpsConflict compares the country of embedded GPS with independent visual
// and textual hints. Metadata is a claim, not a truth: edited or borrowed
// coordinates are common.
func gpsConflict(gpsCountry, analysisCountry string, textClues []solvers.Candidate) string {
	gpsCountry = strings.ToUpper(strings.TrimSpace(gpsCountry))
	if gpsCountry == "" {
		return ""
	}
	var disagree []string
	agree := 0
	if code := strings.ToUpper(strings.TrimSpace(analysisCountry)); len(code) == 2 {
		if code == gpsCountry {
			agree++
		} else {
			disagree = append(disagree, "the vision model says "+code)
		}
	}
	for _, clue := range textClues {
		if clue.Confidence < 0.44 {
			continue
		}
		centroid, ok := solvers.CountryCentroid(clue.Country)
		if !ok {
			continue
		}
		if centroid.Code == gpsCountry {
			agree++
		} else {
			disagree = append(disagree, "visible text says "+centroid.Code)
		}
	}
	if len(disagree) > 0 && agree == 0 {
		return fmt.Sprintf("EXIF GPS (%s) conflicts with %s - the embedded location may be edited or from another file",
			gpsCountry, strings.Join(dedupeStrings(disagree), ", "))
	}
	return ""
}

func mergeMetadata(metas []ingest.Metadata) ingest.Metadata {
	if len(metas) == 1 {
		return metas[0]
	}
	merged := ingest.Metadata{Kind: "collection", Tags: map[string]string{}}
	var sources []string
	for index, meta := range metas {
		if meta.Source != "" {
			sources = append(sources, meta.Source)
		}
		if index == 0 {
			merged.Width = meta.Width
			merged.Height = meta.Height
			merged.Duration = meta.Duration
		}
		if merged.GPS == nil && meta.GPS != nil {
			merged.GPS = meta.GPS
		}
		if merged.CreatedAt == "" {
			merged.CreatedAt = meta.CreatedAt
		}
		if merged.CameraMake == "" {
			merged.CameraMake = meta.CameraMake
		}
		if merged.CameraModel == "" {
			merged.CameraModel = meta.CameraModel
		}
		if merged.Software == "" {
			merged.Software = meta.Software
		}
		if merged.LocationRaw == "" {
			merged.LocationRaw = meta.LocationRaw
		}
		merged.Subtitles = append(merged.Subtitles, meta.Subtitles...)
		for key, value := range meta.Tags {
			merged.Tags[key] = value
		}
		merged.Extraction = appendUnique(merged.Extraction, meta.Extraction...)
	}
	merged.Source = strings.Join(sources, ", ")
	return merged
}

func appendUnique(dst []string, values ...string) []string {
	seen := map[string]bool{}
	for _, value := range dst {
		seen[value] = true
	}
	for _, value := range values {
		if value != "" && !seen[value] {
			seen[value] = true
			dst = append(dst, value)
		}
	}
	return dst
}

// refine narrows the best coarse candidates: it searches the clue tags in a
// wide ring around each one and snaps to the tightest consistent cluster.
func (r *Runner) refine(ctx context.Context, osm *solvers.OSM, candidates []solvers.Candidate, analysis vision.Analysis, progress float64) []solvers.Candidate {
	ranked := rankCandidates(candidates, 3)
	if len(ranked) == 0 {
		return nil
	}
	clueText := append([]string{}, analysis.Clues...)
	clueText = append(clueText, analysis.Landmarks...)
	tags := solvers.TagsFromClues(clueText)
	if len(tags) == 0 {
		return nil
	}
	var out []solvers.Candidate
	for i, top := range ranked {
		if i >= 2 {
			break
		}
		// A named attraction at 400 m is already more specific than a generic
		// park/bridge intersection; only refine genuinely coarse candidates.
		if top.RadiusMeters > 0 && top.RadiusMeters <= 500 {
			continue
		}
		r.emit("refine", fmt.Sprintf("narrowing candidate %d (%s)", i+1, solvers.FormatRadius(top.RadiusMeters)), progress)
		refined, ok := osm.RefineAround(ctx, top, tags, analysis.Landmarks, 800)
		if !ok {
			continue
		}
		refined.Confidence = math.Min(0.92, refined.Confidence+0.04)
		refined.Reasoning = fmt.Sprintf("narrowed from %q (%s): %s",
			top.Name, solvers.FormatRadius(top.RadiusMeters), refined.Reasoning)
		out = append(out, refined)
	}
	return out
}

func tighterRadius(a, b float64) float64 {
	switch {
	case a <= 0:
		return b
	case b <= 0:
		return a
	case a < b:
		return a
	default:
		return b
	}
}

// ReportDir is where the HTML reports are written.
func ReportDir() string {
	if dir, err := os.UserCacheDir(); err == nil {
		dir = filepath.Join(dir, "geohunt", "reports")
		if err := os.MkdirAll(dir, 0o755); err == nil {
			return dir
		}
	}
	return "."
}

func bestCandidate(candidates []solvers.Candidate) *solvers.Candidate {
	var best *solvers.Candidate
	for i := range candidates {
		c := &candidates[i]
		if c.Lat == 0 && c.Lng == 0 {
			continue
		}
		if best == nil || effectiveScore(*c) > effectiveScore(*best) {
			best = c
		}
	}
	return best
}

func rankCandidates(in []solvers.Candidate, limit int) []solvers.Candidate {
	var out []solvers.Candidate
	for _, c := range in {
		if c.Lat < -90 || c.Lat > 90 || c.Lng < -180 || c.Lng > 180 {
			continue
		}
		if c.Lat == 0 && c.Lng == 0 {
			continue
		}
		merged := false
		for i := range out {
			if distanceMeters(out[i].Lat, out[i].Lng, c.Lat, c.Lng) < 1000 {
				agreement := c.Source != out[i].Source
				if c.Confidence > out[i].Confidence {
					c.Reasoning = mergeReason(out[i], c)
					c.RadiusMeters = tighterRadius(out[i].RadiusMeters, c.RadiusMeters)
					if agreement {
						c.Confidence = math.Min(0.99, c.Confidence+0.02)
						c.Reasoning = mergeReason(c, solvers.Candidate{Reasoning: "two independent sources agree"})
					}
					out[i] = c
				} else {
					out[i].Reasoning = mergeReason(out[i], c)
					out[i].RadiusMeters = tighterRadius(out[i].RadiusMeters, c.RadiusMeters)
					if agreement {
						out[i].Confidence = math.Min(0.99, out[i].Confidence+0.02)
					}
				}
				merged = true
				break
			}
		}
		if !merged {
			out = append(out, c)
		}
	}
	sortCandidates(out)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// sortCandidates orders by precision-weighted confidence, so a country
// centroid never outranks a street-level match.
func sortCandidates(candidates []solvers.Candidate) {
	sort.SliceStable(candidates, func(i, j int) bool {
		return effectiveScore(candidates[i]) > effectiveScore(candidates[j])
	})
}

// effectiveScore rewards precision: a country centroid with a decent
// confidence must never outrank a street-level candidate.
func effectiveScore(c solvers.Candidate) float64 {
	weight := 0.8
	switch {
	case c.RadiusMeters <= 0:
		weight = 0.8
	case c.RadiusMeters < 200:
		weight = 1.0
	case c.RadiusMeters < 2000:
		weight = 0.92
	case c.RadiusMeters < 20000:
		weight = 0.8
	case c.RadiusMeters < 200000:
		weight = 0.62
	default:
		weight = 0.45
	}
	return c.Confidence * weight
}

// mergeReason combines two candidates' evidence into a short, readable line:
// fragments are deduplicated (including prefixes from truncated queries) and
// capped, so a wall of repeated Nominatim matches never reaches the report.
func mergeReason(a, b solvers.Candidate) string {
	var fragments []string
	for _, source := range []string{a.Reasoning, b.Reasoning} {
		for _, fragment := range strings.Split(source, " · ") {
			if fragment = strings.TrimSpace(fragment); fragment != "" {
				fragments = append(fragments, fragment)
			}
		}
	}
	seen := map[string]bool{}
	var unique []string
	for _, fragment := range fragments {
		key := normalizeReason(fragment)
		if key == "" {
			continue
		}
		duplicate := false
		for existing := range seen {
			if strings.HasPrefix(key, existing) || strings.HasPrefix(existing, key) {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		seen[key] = true
		unique = append(unique, fragment)
	}
	if len(unique) > 3 {
		unique = append(unique[:3], fmt.Sprintf("+%d more", len(unique)-3))
	}
	return truncate(strings.Join(unique, " · "), 240)
}

func normalizeReason(s string) string {
	s = strings.ToLower(s)
	s = strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == ' ' {
			return r
		}
		return -1
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func distanceMeters(lat1, lng1, lat2, lng2 float64) float64 {
	const earthRadius = 6371000.0
	rad := math.Pi / 180
	dLat := (lat2 - lat1) * rad
	dLng := (lng2 - lng1) * rad
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dLng/2)*math.Sin(dLng/2)
	return 2 * earthRadius * math.Asin(math.Min(1, math.Sqrt(a)))
}

// mostCommon returns the most frequent value, breaking ties alphabetically
// so runs are deterministic.
func mostCommon(tally map[string]int) string {
	best := ""
	bestCount := 0
	for value, count := range tally {
		if count > bestCount || (count == bestCount && value < best) {
			best = value
			bestCount = count
		}
	}
	return best
}

func mergeAnalysis(dst *vision.Analysis, src vision.Analysis) {
	if src.Description != "" {
		if dst.Description != "" {
			dst.Description += " "
		}
		dst.Description += src.Description
	}
	dst.VisibleText = append(dst.VisibleText, src.VisibleText...)
	dst.Landmarks = append(dst.Landmarks, src.Landmarks...)
	dst.Clues = append(dst.Clues, src.Clues...)
	dst.SearchQueries = append(dst.SearchQueries, src.SearchQueries...)
	dst.CandidatePlaces = append(dst.CandidatePlaces, src.CandidatePlaces...)
	if dst.CountryGuess == "" {
		dst.CountryGuess = src.CountryGuess
	}
	if dst.CountryCode == "" {
		dst.CountryCode = src.CountryCode
	}
	if dst.CityGuess == "" {
		dst.CityGuess = src.CityGuess
	}
}

func letterCount(s string) int {
	count := 0
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			count++
		}
	}
	return count
}

// mergeOCRTexts drops OCR variants that are substrings of a better read.
func mergeOCRTexts(texts []string) string {
	var kept []string
	for _, text := range texts {
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		duplicate := false
		for i, existing := range kept {
			switch {
			case existing == text || strings.Contains(existing, text):
				duplicate = true
			case strings.Contains(text, existing):
				kept[i] = text
				duplicate = true
			}
			if duplicate {
				break
			}
		}
		if !duplicate {
			kept = append(kept, text)
		}
	}
	return strings.Join(kept, "\n---\n")
}

func dedupeStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[strings.ToLower(s)] {
			continue
		}
		seen[strings.ToLower(s)] = true
		out = append(out, s)
	}
	return out
}

func truncate(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "…"
}

func guessDate(created string) string {
	created = strings.TrimSpace(created)
	layouts := []string{
		"2006:01:02 15:04:05",
		time.RFC3339,
		"2006-01-02T15:04:05Z",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, created); err == nil {
			return t.Format("2006-01-02")
		}
	}
	if len(created) >= 10 && created[4] == '-' && created[7] == '-' {
		return created[:10]
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
