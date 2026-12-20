//go:build !gui

package nativeui

import "errors"

// Run is the fallback when the binary was built without the "gui" tag.
func Run(Options) error {
	return errors.New("this build has no native GUI: rebuild with `make app` (needs CGO and a C toolchain), or use `geohunt` for the TUI and `geohunt scan` for the CLI")
}
