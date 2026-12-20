# geohunt

OSINT image and video geolocation in a single Go binary, with **zero API keys**.

geohunt takes a photo, a video, a folder of media or a social media URL and
ranks the places it could have been taken. Everything it uses is free and
local-first: embedded metadata, frame extraction, CPU OCR, an optional local
vision model, phone number prefixes, OpenStreetMap, a local
[Tachyon](https://github.com/marselnenaj/tachyon) geocoder, Open-Meteo's
historical archive and audio Doppler analysis. Every external tool and service
is optional - geohunt degrades instead of failing.

## Install

macOS and Linux:

```sh
./install.sh
```

The installer adds Go when missing, installs the optional tools
(`ffmpeg`, `exiftool`, `tesseract`, `yt-dlp`, `vips`, `ollama`), pulls a vision
model that fits your RAM, builds the binary and runs `geohunt doctor`.

Windows and cross-compilation:

```sh
make cross        # dist/geohunt_windows_amd64.exe and the darwin/linux builds
```

Or build from source (Go 1.22+):

```sh
go build -o geohunt .
```

## Quick start

```sh
geohunt                          # interactive dashboard (Bubble Tea)
geohunt scan photo.jpg           # headless scan
geohunt scan a.jpg b.mp4 --open   # several files, one combined analysis
geohunt scan --pick              # choose files with the native picker
geohunt scan https://... --maps  # download with yt-dlp, open the pin in Maps
geohunt doctor                   # hardware tier, tools, local servers
geohunt bench                    # decode / VLM / Overpass speed, recommended flags
geohunt history                  # past scans from the local SQLite database
```

Useful flags: `--offline`, `--json`, `--ollama-host URL`, `--model TAG`,
`--max-frames N`, `--open`, `--maps`, `--pick`.

In the dashboard: `enter` scan, `tab` switch pane, `f` pick files,
`p` Apple Photos (macOS), `m` open in Maps, `o` open the HTML report,
`g` Street View, `h` history, `q` quit. Buttons and toggle chips are also
clickable with the mouse.

## Hardware tiers

`internal/sysprobe` detects the machine and picks defaults:

| Tier | RAM | Frames | Frame size | Default model |
| --- | --- | --- | --- | --- |
| 1 | ≥ 16 GB | 6 | 1600 px | `qwen2.5vl:7b` |
| 2 | 8–15 GB | 3 | 1024 px | `qwen2.5vl:3b` |
| 3 | < 8 GB | 2 | 768 px | `moondream` |

Any Ollama or OpenAI-compatible server (LM Studio, llama.cpp, vLLM, or a remote
Ollama over LAN/Tailscale) works via `--ollama-host`.

## How a scan works

1. **ingest** - local media or `yt-dlp` download (video + info.json).
2. **metadata** - `exiftool -j -n`, `ffprobe`, subtitle telemetry and a pure-Go
   `goexif` fallback; GPS, ISO 6709 location strings, camera, dates.
3. **frames** - `ffmpeg` scene-cut detection, sharpness ranking, optional
   `vips` 2x2 tiling for distant signs; pure-Go scaling for single images.
4. **audio** - Doppler tone tracking: speed and closest-approach distance of
   passing sirens/aircraft (corroborating evidence, not a coordinate).
5. **OCR** - `tesseract --psm 11` when installed.
6. **VLM** - a strict-JSON scene analysis from the local vision model.
7. **solve** - phone prefixes, script/TLD/currency text clues, Nominatim
   (1 req/s), Overpass spatial intersection (strict then relaxed), Tachyon
   forward/reverse, Open-Meteo archive check, then a refinement pass that
   snaps coarse candidates onto tight OSM intersections.
8. **report** - a self-contained Leaflet map with ranked pins, reasoning,
   Street View, Apple Look Around, OSM and Maps links.

Candidates carry an uncertainty radius (`±15 m` for GPS, `±60–150 m` for OSM
intersections, up to hundreds of km for country-level hints), so a country
guess is never presented like a street address.

## Accuracy, honestly

This is an evidence-ranking tool, not a magic pin. Embedded GPS is exact;
strong OSM intersections can land within a street block; everything else is a
hint that narrows the search. Vision models hallucinate - every coordinate
should be checked against the report's links.

The background-noise geolocation technique that inspired the audio stage is
documented in [docs/aircraft-doppler-research.md](docs/aircraft-doppler-research.md):
it measures aircraft Doppler curves and matches them against ADS-B history.
geohunt implements the measurement half (speed and CPA distance); the ADS-B
search half is not included.

## Layout

```
main.go            entrypoint
cmd/               cobra commands + Bubble Tea dashboard + native pickers
internal/sysprobe  hardware/OS/tool detection and tiers
internal/store     pure-Go SQLite cache and scan history
internal/ingest    URL download, metadata, frames, audio Doppler
internal/vision    tesseract OCR and the Ollama/OpenAI VLM client
internal/solvers   phone, text clues, Nominatim/Overpass, Tachyon, weather
internal/pipeline  orchestration with progress callbacks
internal/report    single-file Leaflet HTML report
```

No CGo: builds with `CGO_ENABLED=0` for macOS, Linux and Windows on amd64 and
arm64.
