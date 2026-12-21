# Challenges

The hard parts of building geohunt, in roughly the order they showed up, with
what went wrong and what the code does now.

## 1. "Zero API keys" limits what can be done at all

**Problem.** Most image-geolocation writeups lean on paid vision APIs or
reverse image search. Google Lens has no official API (its nearest official
relative, Cloud Vision Web Detection, needs a key and billing), and services
that return Lens results scrape it.

**Decision.** We refused to wire up an unofficial scraper: it would break the
zero-key promise, the terms of service, and constantly. Everything instead
comes from keyless sources (OSM, Open-Meteo, public tiles) or models the user
runs locally (Ollama VLM, GeoCLIP via `--predictor-cmd`).

**Outcome.** Honest coverage without reverse image search. The report links
Street View, Apple Look Around, OSM, Mapillary and KartaView so a human can do
the visual confirmation the tool cannot.

## 2. Pure Go everywhere, including SQLite

**Problem.** The project must cross-compile to macOS (arm64/amd64), Linux
(amd64/arm64) and Windows with `CGO_ENABLED=0`, but SQLite is a C library and
the desktop GUI toolkit is not pure Go.

**Decision.** `modernc.org/sqlite` (SQLite translated to Go) for storage, and
Fyne behind a `gui` build tag for the optional desktop window.

**Outcome.** All five targets build without CGO. The GUI is opt-in: `make app`
(needs CGO) builds it, `make cross` stays portable, and a stub explains the
difference at runtime.

## 3. Go 1.22 compatibility versus current dependencies

**Problem.** The first `go mod tidy` silently rewrote `go 1.22.0` to
`go 1.26.0` because the newest releases of `modernc.org/sqlite`, `bubbles`,
`bubbletea` and `phonenumbers` require Go 1.23-1.26. That would have broken the
installer's fallback toolchain and most users.

**Decision.** Pin versions that support Go 1.22 (sqlite 1.29.10, bubbles
0.20.0, bubbletea 1.2.4, phonenumbers 1.5.0) and resolve from a clean
`go.mod` so MVS cannot keep newer transitive versions.

**Outcome.** `go 1.22.0` stays in `go.mod`, and every dependency's own `go`
directive is <= 1.22.

## 4. Media formats are a minefield

**Problems and fixes:**

- **ffmpeg drift.** ffmpeg 9 removed `-vsync`; older builds know nothing about
  `-fps_mode`. The extractor now tries `-fps_mode vfr`, then `-vsync vfr`, then
  neither.
- **A printf pattern is not a glob.** Scene frames are written as
  `scene_%04d.jpg`, and `filepath.Glob` never matched that literal `%04d`, so
  extracted frames looked like none. Matching now uses `scene_*.jpg`.
- **No scene cut, no frames.** A clip with no cut made ffmpeg exit non-zero
  before the first-frame fallback ran. The error is remembered and the
  fallback still executes.
- **HEIC/WebP.** The Go standard library cannot decode them. WebP/BMP/TIFF now
  come from `golang.org/x/image`; HEIC is converted by libvips, macOS `sips`,
  or an embedded preview pulled with exiftool, in that order.
- **The 90-second audio cap.** Designed to bound CPU, it silently cut off the
  second flyover of a recording. Audio extraction is now windowed, and the
  flyover command asks for the whole file.

### 2x2 tiling and OCR noise

**Problem.** vips tile OCR was fed in *instead of* the full frame, so a line of
text split across four tiles produced garbage like `IVIAAIIN O TINCT`.

**Decision.** Always OCR the full frame (plus a 2x grayscale variant); tiles are
only merged in when the full frame was almost unreadable.

**Outcome.** Clean text for ordinary images, and tiling still helps dense ones.

## 5. Tesseract is not a mirror detector by character count

**Problem.** The first mirror check compared the number of recognised
characters on the frame and its flip. Tesseract happily returns 19 characters
of mirrored gibberish, so a mirrored image was not flagged.

**Decision.** Parse tesseract's TSV output and weight each word by its
confidence. Mirrored text has the same character count but far lower
confidence.

**Outcome.** A mirrored sign fixture scores 6 against 18 flipped and is
correctly flagged - and geohunt then actually un-mirrors the frames and tiles
before OCR and the VLM run, instead of only warning.

## 6. EXIF is a claim, not a fact

The New Mexico / China report exposed this in layers:

- **A foreign-script sign is weak evidence.** Chinese text in a photo does not
  mean the photo was taken in China. The first "conflict" logic demoted a
  perfectly good GPS fix below a text guess, which is backwards.
- **Ordering regressions.** After the precision-weighted ranking, the
  orientation and solar hint functions re-sorted by raw confidence and undid
  it.
- **The map made it worse.** Fitting the Leaflet view to all pins let one
  country-level outlier zoom the map out to the whole planet.

Other EXIF traps fixed along the way: GPS refs were applied twice to already
signed values, `0,0` (Null Island) and out-of-range coordinates were accepted,
and a GPS tag from a different day was trusted. GPS is now validated,
timestamp-checked (`GPSDateStamp` vs photo time), cross-checked against the
vision model and visible text, annotated on conflict (not silently demoted),
and always ranked by precision. Pins are numbered and coloured, rank 1 opens
its popup, and the map refuses to frame the whole world for an outlier.

## 7. OSM services are rate-limited and flaky

- Nominatim requires about one request per second: a global mutex spaces calls
  and SQLite caches the answers.
- Overpass returned `406 Not Acceptable` until requests sent
  `Accept: application/json`.
- One public Overpass mirror had a broken database and answered with an HTML
  error page; another was at capacity. The client now retries with backoff,
  rejects non-JSON replies, names the failing endpoint, and strips HTML from
  the message.
- A place-name search that is not spatially bounded can match the other side
  of the planet; the near-GPS search uses Nominatim's `viewbox` + `bounded=1`.

## 8. "Only giving country"

**Problem.** Text and phone candidates anchored at country centroids had
country-level confidence comparable to real POI matches, so results looked
country-only.

**Decision.** Introduce the uncertainty radius and rank by precision-weighted
confidence; add structured street/city search, Tachyon forward search, phone
area-code geocoding (`415` -> "San Francisco, CA"), and a refinement pass that
snaps coarse candidates to tight OSM intersections.

**Outcome.** A country centroid now needs a huge confidence advantage to lead,
and the UI always shows `±` so the precision is visible.

## 9. Refinement could destroy a good answer

**Problem.** A 400 m named attraction ("Tokyo Skytree") was "refined" into a
generic park/bridge intersection 30 m away, and the merge kept the higher raw
confidence - the generic cluster - inheriting the landmark's name.

**Decision.** Only refine candidates coarser than 500 m; weight OSM tags by specificity
(a museum beats another park); merge by precision, not raw confidence.

## 10. Reasoning became a wall of text

**Problem.** Merging every candidate within 1 km concatenated dozens of
`Nominatim match for "Tokyo Skytre%` fragments.

**Decision.** Reason in fragments, normalise away punctuation and truncation
artifacts, collapse duplicates and prefixes, keep three, cap at 240
characters; de-duplicate Nominatim hits across queries.

## 11. The VLM is optional, slow and inconsistent

**Problem.** Ollama and LM Studio speak different APIs; models are often not
pulled; frames disagree; a single answer is not reliable.

**Decision.** Auto-detect Ollama vs OpenAI-compatible endpoints at ping time;
parse strict JSON with a tolerant extractor; analyse the sharpest frames;
majority-vote country/city across frames; and use the model as a judge only at
the `max` level, with a bounded confidence nudge.

**Outcome.** Scans keep working when the model is missing (with an explicit
note), and the model's opinion can no longer silently override hard evidence.

## 12. Native desktop app in Go

**Problem.** Fyne needs CGO and has no map widget; the terminal TUI cannot be
"native".

**Decision.** Put the Fyne app behind the `gui` tag, and write the map as a
custom widget: Web Mercator projection, tile fetching with a disk cache, pin
drawing, drag/scroll/tap handling. Test it headlessly with Fyne's test
package.

**Outcome.** A native window with the same scan engine, an interactive map,
details and history, packaged as `geohunt.app` (ICNS icon, Info.plist) or a
Linux `.desktop` entry. The CLI and TUI remain pure Go.

## 13. Native photo selection

**Problem.** The first Photos integration exported whatever was already
highlighted - surprising and wrong. AppleScript export syntax also varies
between macOS versions.

**Decision.** Activate Photos, show a dialog asking the user to select items,
then export the selection; try both `POSIX file` destination forms. Finder,
Explorer and zenity/kdialog/yad cover the other platforms.

**Outcome.** Selection happens in the Photos UI, and cancel is a clean no-op.

## 14. Acoustic aircraft geolocation

**Problem.** Doppler from a passing aircraft gives motion, not a location; the
full method needs historical ADS-B, a DEM and exact curve scoring.

**What is implemented.** Tone tracking, speed from the pitch ratio, CPA
distance from the curve's steepness, and a ring-voting ADS-B search over local
archives with a silence constraint and local refinement.

**Honest limits.** A single event gives a ring, not a point; mirror ambiguity
needs a second event; terrain elevation is not applied; there is no keyless
historical ADS-B API, so the user supplies the archive. The ~100 m figure in
the source video is the author's claim, not something geohunt reproduces.

## 15. Testing things that do not run in CI

- The TUI was validated in a PTY harness that answers terminal queries,
  because Bubble Tea waits for cursor/colour reports that a plain pipe never
  sends.
- The GUI is validated headlessly (`test.NewApp`, `test.NewWindow`) including
  map projection, pin drawing, dragging, zoom anchoring and hit-testing.
- Doppler and ADS-B search are validated on synthetic data with known truth
  (a 25 m/s, 8 m pass is recovered as 24.8 m/s and 6.8 m).
- Several test failures were bugs in the *tests* (integer constant division,
   forgetting the sound propagation delay), which is its own lesson: validate
  the validator.

## 16. Distribution and packaging

**Problem.** A Go project that only works from a checkout is not an app.

**Solution.** `install.sh` detects brew/apt/dnf/pacman, installs Go and the
optional tools, pulls a RAM-appropriate Ollama model, builds with the GUI when
a C toolchain exists, and installs the binary plus a `.app` bundle or desktop
entry. The Makefile provides `build`, `app`, `cross`, `bundle`, `package`,
`doctor` and `clean`. The module path was finalised as
`github.com/wiyw/geohunt` so the published repo and imports agree.
