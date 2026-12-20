package ingest

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"unicode"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"

	"github.com/wiyw/geohunt/internal/sysprobe"
)

// Frame is one representative image taken from the input.
type Frame struct {
	Path      string   `json:"path"`
	Timestamp float64  `json:"timestamp"`
	Sharpness float64  `json:"sharpness"`
	OCRPaths  []string `json:"ocr_paths,omitempty"`

	signature []uint8 // small grayscale thumbnail, for near-duplicate detection
}

// FrameOptions controls frame extraction.
type FrameOptions struct {
	OutDir    string
	MaxFrames int
	MaxDim    int
	Tile      bool // 2x2 vips tiling of each frame for distant signs
}

// ExtractFrames returns up to MaxFrames sharp frames for video input, or a
// single normalized frame for images. Without ffmpeg a video cannot be
// decoded, and the caller degrades to metadata-only analysis.
func ExtractFrames(ctx context.Context, path string, meta Metadata, opts FrameOptions, progress func(string)) ([]Frame, error) {
	if opts.MaxFrames <= 0 {
		opts.MaxFrames = 3
	}
	if opts.MaxDim <= 0 {
		opts.MaxDim = 1024
	}
	if opts.OutDir == "" {
		opts.OutDir = filepath.Dir(path)
	}
	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return nil, err
	}
	if meta.Kind == "image" {
		frame, err := normalizeImage(ctx, path, opts)
		if err != nil {
			return nil, err
		}
		if opts.Tile {
			frame.OCRPaths = tileFrame(ctx, frame.Path)
		}
		return []Frame{frame}, nil
	}
	return extractVideoFrames(ctx, path, opts, progress)
}

func normalizeImage(ctx context.Context, path string, opts FrameOptions) (Frame, error) {
	img, err := decodeImage(path)
	if err != nil {
		// HEIC/HEIF and other exotic formats: convert with whatever the
		// machine has, best first.
		converted := filepath.Join(opts.OutDir, "converted.jpg")
		if convertedPath, convErr := convertImage(ctx, path, converted); convErr == nil {
			return normalizeImage(ctx, convertedPath, opts)
		}
		return Frame{}, fmt.Errorf("cannot decode %s: %w (install vips, or exiftool for HEIC previews)", filepath.Base(path), err)
	}
	resized := resizeToFit(img, opts.MaxDim)
	outPath := filepath.Join(opts.OutDir, "frame_000.jpg")
	if err := writeJPEG(outPath, resized); err != nil {
		return Frame{}, err
	}
	return Frame{Path: outPath, Timestamp: 0, Sharpness: sharpness(resized)}, nil
}

func decodeImage(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	return img, err
}

// convertImage turns an undecodable image (HEIC, HEIF, RAW...) into a JPEG
// with the first converter that works: libvips, macOS sips, or an embedded
// preview pulled with exiftool.
func convertImage(ctx context.Context, source, destination string) (string, error) {
	if bin, ok := sysprobe.Look("vips"); ok {
		if err := exec.CommandContext(ctx, bin, "copy", source, destination).Run(); err == nil {
			return destination, nil
		}
	}
	if runtime.GOOS == "darwin" {
		if bin, ok := sysprobe.Look("sips"); ok {
			if err := exec.CommandContext(ctx, bin, "-s", "format", "jpeg", source, "--out", destination).Run(); err == nil {
				return destination, nil
			}
		}
	}
	if bin, ok := sysprobe.Look("exiftool"); ok {
		for _, tag := range []string{"-PreviewImage", "-ThumbnailImage", "-JpgFromRaw"} {
			out, err := exec.CommandContext(ctx, bin, "-b", tag, source).Output()
			if err == nil && len(out) > 256 {
				if writeErr := os.WriteFile(destination, out, 0o644); writeErr == nil {
					return destination, nil
				}
			}
		}
	}
	return "", errors.New("no converter could read this format")
}

var ptsTimeRe = regexp.MustCompile(`pts_time:([0-9]+(?:\.[0-9]+)?)`)

func extractVideoFrames(ctx context.Context, path string, opts FrameOptions, progress func(string)) ([]Frame, error) {
	ffmpeg, ok := sysprobe.Look("ffmpeg")
	if !ok {
		return nil, errors.New("ffmpeg is not installed: it is needed to extract frames from video")
	}
	pattern := filepath.Join(opts.OutDir, "scene_%04d.jpg")
	globPattern := filepath.Join(opts.OutDir, "scene_*.jpg")
	filter := fmt.Sprintf(`select=gt(scene\,0.22),scale=min(iw\,%d):-2,showinfo`, opts.MaxDim)
	if stale, _ := filepath.Glob(globPattern); len(stale) > 0 {
		for _, file := range stale {
			_ = os.Remove(file)
		}
	}

	// ffmpeg renamed -vsync to -fps_mode; try the modern spelling first and
	// fall back for older builds, then for builds that have neither.
	fpsModes := [][]string{{"-fps_mode", "vfr"}, {"-vsync", "vfr"}, nil}
	var stderr strings.Builder
	var runErr error
	for _, fpsMode := range fpsModes {
		stderr.Reset()
		args := []string{"-hide_banner", "-nostdin", "-loglevel", "info", "-i", path, "-vf", filter}
		args = append(args, fpsMode...)
		args = append(args, "-q:v", "3", pattern)
		cmd := exec.CommandContext(ctx, ffmpeg, args...)
		cmd.Stderr = &stderr
		runErr = cmd.Run()
		if runErr == nil || hasGlob(globPattern) {
			break
		}
		if !strings.Contains(stderr.String(), "Unrecognized option") {
			break
		}
	}
	var sceneErr error
	if runErr != nil && !hasGlob(globPattern) {
		// No scene cut was written; the first-frame fallback below may still
		// succeed, so remember the error instead of giving up now.
		sceneErr = fmt.Errorf("ffmpeg frame extraction failed: %v: %s", runErr, tail(stderr.String(), 5))
	}

	frames := collectSceneFrames(globPattern, stderr.String())
	if len(frames) == 0 {
		first := filepath.Join(opts.OutDir, "first.jpg")
		fallback := exec.CommandContext(ctx, ffmpeg,
			"-hide_banner", "-loglevel", "error", "-i", path,
			"-vf", fmt.Sprintf(`scale=min(iw\,%d):-2`, opts.MaxDim),
			"-frames:v", "1", "-q:v", "3", first,
		)
		if err := fallback.Run(); err == nil {
			if s, err := frameSharpness(first); err == nil {
				frames = []Frame{{Path: first, Timestamp: 0, Sharpness: s}}
			}
		}
	}
	if len(frames) == 0 {
		if sceneErr != nil {
			return nil, sceneErr
		}
		return nil, errors.New("no frames could be extracted from the video")
	}

	for i := range frames {
		if s, sig, err := frameMetrics(frames[i].Path); err == nil {
			frames[i].Sharpness = s
			frames[i].signature = sig
		}
	}
	sort.SliceStable(frames, func(i, j int) bool { return frames[i].Sharpness > frames[j].Sharpness })
	frames = diverseFrames(frames, opts.MaxFrames)
	sort.SliceStable(frames, func(i, j int) bool { return frames[i].Timestamp < frames[j].Timestamp })
	if opts.Tile {
		for i := range frames {
			frames[i].OCRPaths = tileFrame(ctx, frames[i].Path)
		}
	}
	if progress != nil {
		progress(fmt.Sprintf("kept the %d sharpest frame(s)", len(frames)))
	}
	return frames, nil
}

func collectSceneFrames(pattern, stderr string) []Frame {
	matches, _ := filepath.Glob(pattern)
	if len(matches) == 0 {
		return nil
	}
	sort.Strings(matches)
	var times []float64
	for _, m := range ptsTimeRe.FindAllStringSubmatch(stderr, -1) {
		if t, err := strconv.ParseFloat(m[1], 64); err == nil {
			times = append(times, t)
		}
	}
	frames := make([]Frame, 0, len(matches))
	for i, match := range matches {
		fr := Frame{Path: match}
		if i < len(times) {
			fr.Timestamp = times[i]
		}
		frames = append(frames, fr)
	}
	return frames
}

func hasGlob(pattern string) bool {
	matches, _ := filepath.Glob(pattern)
	return len(matches) > 0
}

func tail(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}

// diverseFrames keeps the sharpest frames but skips near-duplicates, so the
// VLM sees different views instead of six copies of the same second.
func diverseFrames(frames []Frame, limit int) []Frame {
	if limit <= 0 {
		limit = len(frames)
	}
	if len(frames) <= 1 {
		return frames
	}
	kept := make([]Frame, 0, limit)
	for _, frame := range frames {
		if len(kept) >= limit {
			break
		}
		duplicate := false
		for _, other := range kept {
			if signatureDiff(frame.signature, other.signature) < 6 {
				duplicate = true
				break
			}
		}
		if !duplicate {
			kept = append(kept, frame)
		}
	}
	if len(kept) < limit {
		for _, frame := range frames {
			if len(kept) >= limit {
				break
			}
			present := false
			for _, other := range kept {
				if other.Path == frame.Path {
					present = true
					break
				}
			}
			if !present {
				kept = append(kept, frame)
			}
		}
	}
	return kept
}

func signatureDiff(a, b []uint8) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 255
	}
	sum := 0.0
	for i := range a {
		d := float64(a[i]) - float64(b[i])
		if d < 0 {
			d = -d
		}
		sum += d
	}
	return sum / float64(len(a))
}

// frameMetrics decodes a frame once and returns its sharpness and a 16x16
// grayscale signature.
func frameMetrics(path string) (float64, []uint8, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, nil, err
	}
	defer f.Close()
	img, err := jpeg.Decode(f)
	if err != nil {
		return 0, nil, err
	}
	return sharpness(img), signature(img), nil
}

func signature(img image.Image) []uint8 {
	const size = 16
	out := make([]uint8, size*size)
	b := img.Bounds()
	for y := 0; y < size; y++ {
		sy := b.Min.Y + y*b.Dy()/size
		for x := 0; x < size; x++ {
			sx := b.Min.X + x*b.Dx()/size
			rr, gg, bb, _ := img.At(sx, sy).RGBA()
			gray := (0.299*float64(rr) + 0.587*float64(gg) + 0.114*float64(bb)) / 256
			out[y*size+x] = uint8(gray)
		}
	}
	return out
}

func frameSharpness(path string) (float64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	img, err := jpeg.Decode(f)
	if err != nil {
		return 0, err
	}
	return sharpness(img), nil
}

// MirrorCheck runs OCR on a frame and on its horizontal mirror. When the
// flipped version yields clearly more letters, the media is probably
// mirrored - which reverses compass directions, driving side and shadows.
func MirrorCheck(ctx context.Context, imgPath string) (mirrored bool, original, flipped float64) {
	original = ocrScore(ctx, imgPath)
	if original < 5 {
		return false, original, 0
	}
	f, err := os.Open(imgPath)
	if err != nil {
		return false, original, 0
	}
	img, err := jpeg.Decode(f)
	_ = f.Close()
	if err != nil {
		return false, original, 0
	}
	flippedPath := strings.TrimSuffix(imgPath, filepath.Ext(imgPath)) + "_mirror.jpg"
	if err := writeJPEG(flippedPath, flipHorizontal(img)); err != nil {
		return false, original, 0
	}
	flipped = ocrScore(ctx, flippedPath)
	return flipped > original*1.4 && flipped >= 8, original, flipped
}

// ocrScore is tesseract's confidence summed over recognised letters: mirrored
// text still produces characters, but at much lower confidence.
func ocrScore(ctx context.Context, imgPath string) float64 {
	bin, ok := sysprobe.Look("tesseract")
	if !ok {
		return 0
	}
	out, err := exec.CommandContext(ctx, bin, imgPath, "stdout", "--psm", "11", "tsv").Output()
	if err != nil {
		return 0
	}
	score := 0.0
	for lineNumber, line := range strings.Split(string(out), "\n") {
		if lineNumber == 0 {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 12 {
			continue
		}
		confidence, err := strconv.ParseFloat(fields[10], 64)
		if err != nil || confidence <= 0 {
			continue
		}
		letters := 0
		for _, r := range fields[11] {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				letters++
			}
		}
		score += confidence / 100 * float64(letters)
	}
	return score
}

// FlipFrame writes an un-mirrored JPEG copy and returns its path.
func FlipFrame(path string) (string, error) {
	img, err := decodeImage(path)
	if err != nil {
		return "", err
	}
	out := strings.TrimSuffix(path, filepath.Ext(path)) + "_unmirrored.jpg"
	if err := writeJPEG(out, flipHorizontal(img)); err != nil {
		return "", err
	}
	return out, nil
}

// PrepareOCRVariants returns the image plus a 2x grayscale enlargement when
// the image is small: tesseract reads small signs much better that way.
func PrepareOCRVariants(path, outDir string) []string {
	variants := []string{path}
	img, err := decodeImage(path)
	if err != nil {
		return variants
	}
	b := img.Bounds()
	if b.Dx() >= 2000 || b.Dy() >= 2000 || b.Dx() < 8 || b.Dy() < 8 {
		return variants
	}
	gray := image.NewGray(image.Rect(0, 0, b.Dx()*2, b.Dy()*2))
	for y := 0; y < gray.Bounds().Dy(); y++ {
		sy := (float64(y)+0.5)/2 - 0.5
		y0 := int(math.Floor(sy))
		fy := sy - float64(y0)
		for x := 0; x < gray.Bounds().Dx(); x++ {
			sx := (float64(x)+0.5)/2 - 0.5
			x0 := int(math.Floor(sx))
			fx := sx - float64(x0)
			c := bilinear(img, b.Min.X+x0, b.Min.Y+y0, fx, fy)
			gray.SetGray(x, y, color.Gray{Y: uint8(0.299*float64(c.R) + 0.587*float64(c.G) + 0.114*float64(c.B))})
		}
	}
	out := filepath.Join(outDir, strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))+"_ocr2x.png")
	f, err := os.Create(out)
	if err != nil {
		return variants
	}
	defer f.Close()
	if err := png.Encode(f, gray); err != nil {
		return variants
	}
	return append(variants, out)
}

func flipHorizontal(img image.Image) image.Image {
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			dst.Set(x, y, img.At(b.Min.X+b.Dx()-1-x, b.Min.Y+y))
		}
	}
	return dst
}

// sharpness is the variance of the Laplacian, a standard blur measure:
// blurry frames score low and are discarded first.
func sharpness(img image.Image) float64 {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 3 || h < 3 {
		return 0
	}
	gray := make([]float64, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			gray[y*w+x] = 0.299*float64(r>>8) + 0.587*float64(g>>8) + 0.114*float64(bl>>8)
		}
	}
	var sum, sumSq, n float64
	for y := 1; y < h-1; y++ {
		for x := 1; x < w-1; x++ {
			i := y*w + x
			lap := -4*gray[i] + gray[i-1] + gray[i+1] + gray[i-w] + gray[i+w]
			sum += lap
			sumSq += lap * lap
			n++
		}
	}
	if n == 0 {
		return 0
	}
	mean := sum / n
	return sumSq/n - mean*mean
}

func writeJPEG(path string, img image.Image) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return jpeg.Encode(f, img, &jpeg.Options{Quality: 88})
}

func resizeToFit(src image.Image, maxDim int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= maxDim && h <= maxDim {
		return src
	}
	scale := float64(maxDim) / float64(w)
	if h > w {
		scale = float64(maxDim) / float64(h)
	}
	nw := int(float64(w) * scale)
	nh := int(float64(h) * scale)
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	for y := 0; y < nh; y++ {
		sy := (float64(y)+0.5)*float64(h)/float64(nh) - 0.5
		y0 := int(math.Floor(sy))
		fy := sy - float64(y0)
		for x := 0; x < nw; x++ {
			sx := (float64(x)+0.5)*float64(w)/float64(nw) - 0.5
			x0 := int(math.Floor(sx))
			fx := sx - float64(x0)
			dst.Set(x, y, bilinear(src, x0, y0, fx, fy))
		}
	}
	return dst
}

func bilinear(src image.Image, x0, y0 int, fx, fy float64) color.RGBA {
	b := src.Bounds()
	clamp := func(x, y int) color.RGBA {
		if x < b.Min.X {
			x = b.Min.X
		}
		if x >= b.Max.X {
			x = b.Max.X - 1
		}
		if y < b.Min.Y {
			y = b.Min.Y
		}
		if y >= b.Max.Y {
			y = b.Max.Y - 1
		}
		r, g, bl, a := src.At(x, y).RGBA()
		return color.RGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(bl >> 8), A: uint8(a >> 8)}
	}
	c00 := clamp(x0, y0)
	c10 := clamp(x0+1, y0)
	c01 := clamp(x0, y0+1)
	c11 := clamp(x0+1, y0+1)
	mix := func(a, b uint8, f float64) uint8 {
		return uint8(float64(a)*(1-f) + float64(b)*f)
	}
	return color.RGBA{
		R: mix(mix(c00.R, c10.R, fx), mix(c01.R, c11.R, fx), fy),
		G: mix(mix(c00.G, c10.G, fx), mix(c01.G, c11.G, fx), fy),
		B: mix(mix(c00.B, c10.B, fx), mix(c01.B, c11.B, fx), fy),
		A: 255,
	}
}

// tileFrame cuts a frame into four quadrants with vips so OCR can read small,
// distant text (signs, plates) that would be lost when downscaled.
func tileFrame(ctx context.Context, path string) []string {
	bin, ok := sysprobe.Look("vips")
	if !ok {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	cfg, _, err := image.DecodeConfig(f)
	_ = f.Close()
	if err != nil || cfg.Width < 4 || cfg.Height < 4 {
		return nil
	}
	w, h := cfg.Width/2, cfg.Height/2
	base := strings.TrimSuffix(path, filepath.Ext(path))
	names := []string{"tl", "tr", "bl", "br"}
	var out []string
	for i := 0; i < 4; i++ {
		left := (i % 2) * w
		top := (i / 2) * h
		dst := fmt.Sprintf("%s_tile_%s.jpg", base, names[i])
		cmd := exec.CommandContext(ctx, bin, "crop", path, dst,
			strconv.Itoa(left), strconv.Itoa(top), strconv.Itoa(w), strconv.Itoa(h))
		if err := cmd.Run(); err == nil {
			out = append(out, dst)
		}
	}
	return out
}
