package cmd

import (
	"github.com/spf13/cobra"

	"github.com/wiyw/geohunt/internal/nativeui"
	"github.com/wiyw/geohunt/internal/store"
	"github.com/wiyw/geohunt/internal/sysprobe"
)

var guiCmd = &cobra.Command{
	Use:   "gui",
	Short: "Open the native desktop app",
	Long: `Open geohunt in a native desktop window.

The window drives the same scan pipeline as the TUI and the CLI: add images,
videos or URLs, toggle offline mode, OCR and the weather check, watch live
progress and read the ranked candidates with Maps, Street View and OSM links.

The desktop toolkit needs CGO, so this command is only available in binaries
built with "make app" (the default "make build" and the cross-compiled
binaries keep the GUI out and remain pure Go).`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return launchGUI()
	},
}

func launchGUI() error {
	profile := sysprobe.Probe()
	var st *store.Store
	if opened, err := store.Open(""); err == nil {
		st = opened
		defer st.Close()
	}
	return nativeui.Run(nativeui.Options{
		Offline:    flagOffline,
		OCR:        true,
		Weather:    !flagOffline,
		Model:      flagModel,
		OllamaHost: flagOllamaHost,
		MaxFrames:  flagMaxFrames,
		Level:      flagLevel,
		Profile:    profile,
		Store:      st,
	})
}

func init() {
	rootCmd.AddCommand(guiCmd)
}
