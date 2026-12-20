// Package nativeui is geohunt's optional native desktop window, built on Fyne.
//
// It is compiled only with the "gui" build tag (make app), because the desktop
// toolkit needs CGO on macOS and Linux. Without the tag, Run explains how to
// get a build that has it, and the CLI and TUI keep working everywhere.
package nativeui

import (
	"github.com/wiyw/geohunt/internal/store"
	"github.com/wiyw/geohunt/internal/sysprobe"
)

// Options configures the desktop app.
type Options struct {
	Offline    bool
	OCR        bool
	Weather    bool
	Model      string
	OllamaHost string
	MaxFrames  int
	Level      string
	Profile    sysprobe.Profile
	Store      *store.Store
}
