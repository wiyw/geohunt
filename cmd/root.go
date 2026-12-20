// Package cmd wires the geohunt command line: the Cobra commands, the
// headless scan, the Bubble Tea dashboard and the small terminal report
// helpers they share.
package cmd

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"
)

var (
	flagOllamaHost   string
	flagModel        string
	flagOffline      bool
	flagMaxFrames    int
	flagJSON         bool
	flagPredictorCmd string
	flagLevel        string

	appVersion = "dev"
	appCommit  = "none"
)

var (
	titleStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.AdaptiveColor{Light: "#8250df", Dark: "#d2a8ff"})
	subtleStyle = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#59636e", Dark: "#8b949e"})
	accentStyle = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#0969da", Dark: "#58a6ff"})
	okStyle     = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#1a7f37", Dark: "#3fb950"})
	warnStyle   = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#9a6700", Dark: "#d29922"})
	errStyle    = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#cf222e", Dark: "#f85149"})
)

// SetVersion receives the build-time version stamped by main/main.go.
func SetVersion(version, commit string) {
	appVersion = version
	appCommit = commit
}

var rootCmd = &cobra.Command{
	Use:   "geohunt",
	Short: "OSINT image and video geolocation with zero API keys",
	Long: `geohunt locates where an image or video was taken.

It combines embedded EXIF/container metadata, scene-cut frame extraction,
CPU OCR, an optional local vision model (Ollama or any OpenAI-compatible
server), phone-number prefixes, OpenStreetMap Nominatim/Overpass, a local
Tachyon server and Open-Meteo's historical archive. Every external tool and
service is optional: geohunt degrades gracefully instead of failing.

Run geohunt with no arguments for the interactive dashboard, or use
"geohunt scan <file-or-url>" for headless operation.`,
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		if launchedFromAppBundle() {
			return launchGUI()
		}
		return runTUI()
	},
}

// launchedFromAppBundle detects the macOS .app wrapper, where there is no
// terminal and the window is what the user expects.
func launchedFromAppBundle() bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	executable, err := os.Executable()
	if err != nil {
		return false
	}
	return strings.Contains(filepath.ToSlash(executable), ".app/Contents/MacOS/")
}

func init() {
	persistent := rootCmd.PersistentFlags()
	persistent.StringVar(&flagOllamaHost, "ollama-host", "", "Ollama or LM Studio base URL (default http://127.0.0.1:11434)")
	persistent.StringVar(&flagModel, "model", "", "vision model tag (default depends on the hardware tier)")
	persistent.BoolVar(&flagOffline, "offline", false, "disable all network calls (OSM, weather, remote VLM)")
	persistent.IntVar(&flagMaxFrames, "max-frames", 0, "maximum video frames to analyze (0 = hardware default)")
	persistent.BoolVar(&flagJSON, "json", false, "emit machine-readable JSON")
	persistent.StringVar(&flagPredictorCmd, "predictor-cmd", "", "optional local ML model command that prints JSON coordinates (e.g. \"python3 scripts/geoclip_predict.py\")")
	persistent.StringVar(&flagLevel, "level", "max", "effort level: max (whole chain), balanced or fast")

	rootCmd.AddCommand(scanCmd, doctorCmd, benchCmd, historyCmd)
	rootCmd.Version = appVersion
}

// Execute runs the CLI.
func Execute() error {
	return rootCmd.Execute()
}

// renderTable draws a plain aligned table with a bold header and rule.
func renderTable(headers []string, rows [][]string) string {
	widths := make([]int, len(headers))
	for i, header := range headers {
		widths[i] = len([]rune(header))
	}
	for _, row := range rows {
		for i := range headers {
			if i < len(row) {
				if width := len([]rune(row[i])); width > widths[i] {
					widths[i] = width
				}
			}
		}
	}
	var b strings.Builder
	headerCells := make([]string, len(headers))
	for i, header := range headers {
		headerCells[i] = padRight(header, widths[i])
	}
	b.WriteString(lipgloss.NewStyle().Bold(true).Render(strings.Join(headerCells, "  ")))
	b.WriteString("\n")
	rule := make([]string, len(headers))
	for i := range headers {
		rule[i] = strings.Repeat("─", widths[i])
	}
	b.WriteString(subtleStyle.Render(strings.Join(rule, "  ")))
	b.WriteString("\n")
	for _, row := range rows {
		cells := make([]string, len(headers))
		for i := range headers {
			value := ""
			if i < len(row) {
				value = row[i]
			}
			cells[i] = padRight(value, widths[i])
		}
		b.WriteString(strings.Join(cells, "  "))
		b.WriteString("\n")
	}
	return b.String()
}

func padRight(s string, width int) string {
	length := len([]rune(s))
	if length >= width {
		return s
	}
	return s + strings.Repeat(" ", width-length)
}
