# Architecture

geohunt is one Go binary that turns media into ranked location candidates. It
has three frontends (terminal dashboard, headless CLI, optional native desktop
window) over a single scan engine, and it is built to run with no API keys and
no mandatory external service.

```
                       +-------------------------------+
  image / video / URL  |           pipeline            |
  -------------------> |  ingest -> metadata -> frames |
                       |      -> audio -> OCR -> VLM   |
                       |      -> solvers -> ranking    |
                       |      -> hints -> report       |
                       +---------------+---------------+
                                       |
              +------------------------+------------------------+
              |                        |                        |
        cmd/scan.go               cmd/tui.go             internal/nativeui
        (headless CLI)         (Bubble Tea TUI)          (Fyne window, gui tag)
```

## Design principles

1. **Zero API keys.** Only keyless services are used: OpenStreetMap Nominatim
   and Overpass, Open-Meteo, public OSM tiles, and a local Tachyon server or
   local models when the user runs them.
2. **Nothing is mandatory.** Every binary (`ffmpeg`, `exiftool`, `tesseract`,
   `yt-dlp`, `vips`, `ollama`, `tachyon`) and every network service is an
   optional capability. Missing pieces remove a stage or switch it to a
   fallback; they never abort a scan.
3. **Accuracy is presented honestly.** Every candidate carries a confidence
   *and* an uncertainty radius. A country centroid can never be displayed like
   a street address: ranking is precision-weighted, not just confidence-sorted.
4. **One engine, three frontends.** The pipeline reports progress through a
   callback (`func(pipeline.Event)`), so the CLI, the TUI and the desktop app
   share exactly the same behaviour.

## Packages

| Package | Responsibility |
|---|---|
| `main` | version stamping, calls `cmd.Execute()` |
| `cmd` | Cobra commands, Bubble Tea dashboard, CLI tables, native pickers |
| `internal/sysprobe` | OS/arch, RAM, GPU backend, optional binaries, hardware tier |
| `internal/store` | pure-Go SQLite (`modernc.org/sqlite`): TTL cache and scan history |
| `internal/ingest` | URL download, EXIF/container metadata, frame extraction, audio/Doppler |
| `internal/vision` | tesseract OCR and the Ollama / OpenAI-compatible VLM client |
| `internal/solvers` | phone, text clues, Nominatim/Overpass, Tachyon, Open-Meteo, solar geometry |
| `internal/adsb` | historical ADS-B archive loader (JSONL, tar1090, OpenSky, CSV) |
| `internal/flyover` | aircraft Doppler measurement and ADS-B candidate search |
| `internal/predictor` | runs an optional local ML model command and parses its JSON |
| `internal/picker` | native file pickers (Finder, Apple Photos, Explorer, zenity/kdialog/yad) |
| `internal/nativeui` | Fyne desktop app behind the `gui` build tag (plus its pure-Go stub) |
| `internal/pipeline` | orchestration, ranking, hints, report and history writing |
| `internal/report` | single-file Leaflet HTML report and cross-platform browser opener |

## Scan data flow

`pipeline.Runner.Run` walks these stages, emitting progress events:

1. **Probe.** `sysprobe.Probe` reads RAM (`sysctl`, `/proc/meminfo`, WMIC or
   PowerShell), GPU backend (Metal, CUDA, ROCm, CPU), installed tools, and
   assigns a hardware tier.
2. **Ingest.** Local paths are checked; URLs are downloaded with `yt-dlp`
   (media plus `info.json`) into a per-input subdirectory. Several inputs are
   accepted and combined into one analysis.
3. **Metadata.** `exiftool -j -n`, `ffprobe` and a pure-Go `goexif` fallback
   contribute GPS, ISO 6709 location strings, capture time (with offset when
   known), camera, subtitles and container tags. Coordinates are validated
   (range, Null Island), GPS timestamps are cross-checked against the photo
   time, and warnings are surfaced rather than hidden.
4. **Frames.** Videos go through `ffmpeg` scene-cut detection
   (`select=gt(scene,0.22)`), sharpness ranking, near-duplicate filtering and
   optional `vips` 2x2 tiling. Images are decoded with Go decoders (JPEG, PNG,
   GIF, WebP, BMP, TIFF) and converted with `vips`, macOS `sips` or an
   `exiftool` preview for HEIC/HEIF.
5. **Mirror check.** Tesseract confidence on the frame and its horizontal flip
   detects mirrored media; frames and tiles are then un-mirrored and
   direction-based hints are corrected.
6. **Audio.** ffmpeg decodes mono 16 kHz PCM; an FFT spectrogram tracks the
   dominant tone; the Doppler estimator derives speed and closest-approach
   (CPA) distance from the curve.
7. **OCR.** tesseract (`--psm 11`) on the full frame, a 2x grayscale variant,
   and vips tiles when the full frame is unreadable.
8. **Vision.** The local VLM reads the sharpest frames and returns strict JSON:
   description, visible text, landmarks, country + ISO code, city, specific
   place, candidate places, driving side, shadow direction, sun elevation and
   search queries. Multi-frame answers are merged and majority-voted.
9. **Solve.** Candidate sources are merged: embedded GPS, phone-prefix
   geocoding, writing-system/TLD/currency/country text clues, Nominatim
   free-text/structured/near-GPS search, Overpass spatial intersection (with a
   second relaxed pass), Tachyon forward/reverse, an optional local ML model,
   the Open-Meteo archive and solar/shadow geometry.
10. **Rank and refine.** Candidates are merged within 1 km (independent
    sources reinforce each other), ordered by precision-weighted confidence,
    oriented/shadow hints adjust them, and coarse candidates are refined
    against tight OSM intersections (800 m -> 80 m -> 30 m). At `max` level
    the VLM judge re-orders the top candidates and one more refinement round
    follows.
11. **Report.** A self-contained Leaflet page with numbered pins, evidence,
    Maps/Street View/Apple Look Around/OSM/Mapillary/KartaView links is
    written, and the scan is stored in SQLite.

## Candidate model

```go
type Candidate struct {
    Source       string  // metadata, ml, phone, text, nominatim, overpass, tachyon, solar
    Name         string
    Country      string
    Region       string
    Lat, Lng     float64
    Confidence   float64
    RadiusMeters float64
    Reasoning    string
}
```

Ranking uses `Confidence * radiusWeight(RadiusMeters)`:

| Radius | Weight |
|---|---|
| <= 200 m | 1.00 |
| < 2 km | 0.92 |
| < 20 km | 0.80 |
| < 200 km | 0.62 |
| larger | 0.45 |

Typical radii: embedded GPS 15 m, tight OSM intersection 30-120 m, Tachyon
150 m, Nominatim POI 400-800 m, city 10 km, country centroid 500 km.

## Levels and tiers

`--level max` (default) runs everything. `balanced` uses two VLM frames and
drops the judge and the second refinement. `fast` uses one VLM frame, one
Overpass pass and shorter query lists. `--offline` disables every network
call while keeping local tools, Tachyon and the predictor available.

Hardware tiers set the defaults for frames, frame size and model:

| Tier | RAM | Frames | Size | Model |
|---|---|---|---|---|
| 1 | >= 16 GB | 6 | 1600 px | `qwen2.5vl:7b` |
| 2 | 8-15 GB | 3 | 1024 px | `qwen2.5vl:3b` |
| 3 | < 8 GB | 2 | 768 px | `moondream` |

## Native desktop app

The GUI is Fyne, and Fyne needs CGO on desktop, so it lives behind the `gui`
build tag:

- `make build` / `make cross` stay `CGO_ENABLED=0` and include a stub that
  explains how to get the GUI.
- `make app` builds with `-tags gui` and CGO.
- `make bundle` wraps it into `geohunt.app` (Info.plist, ICNS icon) and a zip;
  `install.sh` installs it to `/Applications` or `~/Applications`, or a
  `.desktop` entry on Linux.

The window is a two-pane layout: a scan form with effort level, toggles and
model settings on the left; activity, candidates, a **built-in tile map**,
details and history on the right. The map is a custom Fyne widget rather than
a web view: Web Mercator projection, on-disk tile cache, drawn pins, drag to
pan, scroll to zoom around the pointer and pin hit-testing.

## Flyover search

`geohunt flyover` is a second, aircraft-specific solver:

```
audio -> tone track -> flyover events (v, CPA distance, CPA time)
ADS-B archive -> tracks (position/altitude per second)
candidate grid -> ring voting -> silence constraint -> local refinement -> map
```

It reads local ADS-B archives (the video's method needs a day of tracks, and
there is no keyless historical API), computes for each event the emission time
and the horizontal ring that would explain the measured slant distance, votes
for grid cells, rejects points where other aircraft would have been audible,
and refines the winners to a quarter of the grid spacing. A single event gives
a ring; two events from different directions intersect.

## Persistence and caching

`internal/store` keeps a SQLite database in the platform cache directory:

- `cache(key, value, expires_at)` for Nominatim (7 days), Overpass (24 h),
  reverse geocoding (30 days) and other HTTP answers.
- `scans(...)` with input, timestamps, tier, model, candidate count, top
  candidate, coordinates, report path and the full candidate JSON.

Expired cache rows are pruned when the database opens.

## Building and testing

- `make build` (pure Go), `make app` (native GUI), `make cross` (five
  targets), `make bundle`/`make package`.
- `install.sh` installs Go when missing, the optional tools, a RAM-appropriate
  Ollama model, builds the binary (GUI when the toolchain allows it) and runs
  `geohunt doctor`.
- Tests use headless Fyne (`test.NewApp`), synthetic Doppler audio with known
  speed/CPA, synthetic ADS-B tracks, fake Tachyon and predictor servers, a PTY
  harness for the TUI, and fixtures for mirrored text and EXIF edge cases.
