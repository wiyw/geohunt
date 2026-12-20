// Package ingest turns a local image/video or a social media URL into
// metadata and a small set of representative frames ready for OCR and VLMs.
package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/wiyw/geohunt/internal/sysprobe"
)

// Downloaded describes what yt-dlp produced for a URL input.
type Downloaded struct {
	Dir       string
	MediaPath string
	InfoPath  string
	Title     string
	SourceURL string
}

type ytInfo struct {
	Title    string  `json:"title"`
	ID       string  `json:"id"`
	Ext      string  `json:"ext"`
	Duration float64 `json:"duration"`
}

// IsURL reports whether input looks like an http(s) URL.
func IsURL(input string) bool {
	u, err := url.Parse(strings.TrimSpace(input))
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// Download fetches a URL with yt-dlp (video plus info.json metadata).
func Download(ctx context.Context, rawURL, workDir string, progress func(string)) (Downloaded, error) {
	out := Downloaded{Dir: workDir, SourceURL: rawURL}
	bin, ok := sysprobe.Look("yt-dlp")
	if !ok {
		return out, errors.New("yt-dlp is not installed: install it to scan URLs, or download the media yourself and pass the local file")
	}
	if progress != nil {
		progress("downloading media with yt-dlp")
	}
	template := filepath.Join(workDir, "source.%(ext)s")
	args := []string{
		"--no-playlist", "--no-warnings", "--write-info-json",
		"--merge-output-format", "mp4",
		"-f", "bv*+ba/b",
		"-o", template,
		rawURL,
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	var output strings.Builder
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Run(); err != nil {
		return out, fmt.Errorf("yt-dlp failed: %v: %s", err, lastLines(output.String(), 3))
	}
	matches, _ := filepath.Glob(filepath.Join(workDir, "source.*"))
	for _, match := range matches {
		switch {
		case strings.HasSuffix(match, ".info.json"):
			out.InfoPath = match
		case strings.HasSuffix(match, ".json"), strings.HasSuffix(match, ".part"),
			strings.HasSuffix(match, ".ytdl"):
			// metadata or partial downloads, not media
		default:
			out.MediaPath = match
		}
	}
	if out.MediaPath == "" {
		return out, errors.New("yt-dlp finished but no media file was found")
	}
	if out.InfoPath != "" {
		if data, err := os.ReadFile(out.InfoPath); err == nil {
			var info ytInfo
			if json.Unmarshal(data, &info) == nil {
				out.Title = info.Title
			}
		}
	}
	if progress != nil {
		progress("downloaded " + filepath.Base(out.MediaPath))
	}
	return out, nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}
