// Package vision extracts text and scene understanding from frames: fast CPU
// OCR through tesseract and a pluggable HTTP client for Ollama or any
// OpenAI-compatible vision server.
package vision

import (
	"context"
	"os/exec"
	"strings"

	"github.com/wiyw/geohunt/internal/sysprobe"
)

// OCRAvailable reports whether tesseract is installed.
func OCRAvailable() bool {
	_, ok := sysprobe.Look("tesseract")
	return ok
}

// OCR runs tesseract in sparse-text mode and returns the extracted text.
func OCR(ctx context.Context, imgPath string) (string, error) {
	bin, ok := sysprobe.Look("tesseract")
	if !ok {
		return "", exec.ErrNotFound
	}
	out, err := exec.CommandContext(ctx, bin, imgPath, "stdout", "--psm", "11").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
