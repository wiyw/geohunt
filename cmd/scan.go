package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/wiyw/geohunt/internal/picker"
	"github.com/wiyw/geohunt/internal/pipeline"
	"github.com/wiyw/geohunt/internal/report"
	"github.com/wiyw/geohunt/internal/solvers"
	"github.com/wiyw/geohunt/internal/store"
	"github.com/wiyw/geohunt/internal/sysprobe"
)

var (
	scanOpen bool
	scanPick bool
	scanMaps bool
)

var scanCmd = &cobra.Command{
	Use:   "scan [file-or-url ...]",
	Short: "Run a headless geolocation scan",
	Long: `Run one scan without the dashboard: ingest every input, read metadata,
extract frames, OCR them, ask the vision model, query the solvers and write an
HTML map. Several images or videos are combined into one analysis, which is
much more accurate than scanning them one by one.

The summary table is printed to stdout; live progress goes to stderr, so
--json stays machine-readable.`,
	Args: cobra.ArbitraryArgs,
	RunE: runScan,
}

func init() {
	scanCmd.Flags().BoolVar(&scanOpen, "open", false, "open the generated HTML map when the scan finishes")
	scanCmd.Flags().BoolVar(&scanPick, "pick", false, "open the native file picker and add the chosen files")
	scanCmd.Flags().BoolVar(&scanMaps, "maps", false, "open the top candidate in the system maps app")
}

func scanOptions(inputs []string, profile sysprobe.Profile) pipeline.Options {
	opts := pipeline.Options{
		Inputs:       inputs,
		Offline:      flagOffline,
		UseOCR:       true,
		UseWeather:   !flagOffline,
		UseTachyon:   true,
		MaxFrames:    flagMaxFrames,
		Model:        flagModel,
		OllamaHost:   flagOllamaHost,
		Profile:      profile,
		PredictorCmd: flagPredictorCmd,
		Level:        flagLevel,
	}
	if opts.MaxFrames <= 0 {
		opts.MaxFrames = profile.MaxFrames
	}
	if opts.Model == "" {
		opts.Model = profile.DefaultModel
	}
	return opts
}

func runScan(cmd *cobra.Command, args []string) error {
	inputs := append([]string{}, args...)
	if scanPick {
		picked, err := picker.PickFiles(context.Background(), "files")
		if err != nil && !errors.Is(err, picker.ErrCancelled) {
			return err
		}
		inputs = append(inputs, picked...)
	}
	if len(inputs) == 0 {
		return errors.New("give at least one file or URL, or use --pick")
	}
	profile := sysprobe.Probe()
	var st *store.Store
	if opened, err := store.Open(""); err == nil {
		st = opened
		defer st.Close()
	}
	opts := scanOptions(inputs, profile)

	progress := func(event pipeline.Event) {
		if flagJSON {
			return
		}
		fmt.Fprintf(os.Stderr, "\r%s %5.1f%%  %-10s %s\033[K",
			accentStyle.Render("▸"), event.Progress*100, event.Stage, truncateName(event.Message, 96))
	}

	result, err := pipeline.New(opts, progress, st).Run(context.Background())
	if !flagJSON {
		fmt.Fprintln(os.Stderr)
	}
	if err != nil {
		return err
	}
	if flagJSON {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(result)
	}
	printScanSummary(result)
	if scanOpen && result.ReportPath != "" {
		if err := report.OpenBrowser(result.ReportPath); err != nil {
			fmt.Fprintln(os.Stderr, warnStyle.Render("could not open the report: ")+err.Error())
		}
	}
	if scanMaps {
		if len(result.Candidates) == 0 {
			fmt.Fprintln(os.Stderr, warnStyle.Render("no candidate to open in maps"))
		} else if err := report.OpenBrowser(report.MapsURL(result.Candidates[0].Lat, result.Candidates[0].Lng)); err != nil {
			fmt.Fprintln(os.Stderr, warnStyle.Render("could not open maps: ")+err.Error())
		}
	}
	return nil
}

// noCandidateHint turns the pipeline notes into one actionable sentence.
func noCandidateHint(result *pipeline.Result) string {
	notes := strings.ToLower(strings.Join(result.Notes, " "))
	switch {
	case len(result.Frames) == 0:
		return "No frames could be extracted: install ffmpeg (and vips or exiftool for HEIC)."
	case strings.Contains(notes, "vision model unavailable"):
		return "The vision model was unreachable: start Ollama (ollama serve) or pass --ollama-host."
	case strings.Contains(notes, "tesseract not installed"):
		return "OCR was skipped and no searchable names were found: install tesseract."
	case strings.Contains(notes, "overpass") && strings.Contains(notes, "failed"):
		return "The map services failed: check your connection, or run a local Tachyon server."
	}
	return "An obvious landmark still needs one of: a reachable vision model, OCR text with a country clue, EXIF GPS, or a working OSM/Tachyon service."
}

func coordinateCell(candidate solvers.Candidate) string {
	cell := fmt.Sprintf("%.5f, %.5f", candidate.Lat, candidate.Lng)
	if candidate.RadiusMeters > 0 {
		cell += " " + solvers.FormatRadius(candidate.RadiusMeters)
	}
	return cell
}

func printScanSummary(result *pipeline.Result) {
	fmt.Printf("%s %s\n", titleStyle.Render("geohunt"), result.Input)
	fmt.Printf("%s tier %d (%s) · model %s · %s\n",
		subtleStyle.Render("engine"), result.Tier, result.TierName, result.Model,
		result.FinishedAt.Sub(result.StartedAt).Round(time.Millisecond))
	if summary := result.Metadata.Summary(); summary != "" {
		fmt.Printf("%s %s\n", subtleStyle.Render("metadata"), summary)
	}
	if result.Analysis.Description != "" {
		fmt.Printf("%s %s\n", subtleStyle.Render("analysis"), truncateName(result.Analysis.Description, 220))
	}
	if len(result.Candidates) == 0 {
		fmt.Println(warnStyle.Render("No coordinates derived."))
		fmt.Println("  " + noCandidateHint(result))
	} else {
		fmt.Println()
		rows := make([][]string, 0, len(result.Candidates))
		for i, candidate := range result.Candidates {
			rows = append(rows, []string{
				fmt.Sprintf("%d", i+1),
				fmt.Sprintf("%.0f%%", candidate.Confidence*100),
				truncateName(candidate.Name, 46),
				coordinateCell(candidate),
				candidate.Source,
			})
		}
		fmt.Print(renderTable([]string{"#", "CONF", "CANDIDATE", "COORDINATES", "SOURCE"}, rows))
		top := result.Candidates[0]
		fmt.Printf("\n%s %s\n", accentStyle.Render("Street View:"), report.StreetViewURL(top.Lat, top.Lng))
	}
	if result.ReportPath != "" {
		fmt.Printf("%s %s\n", accentStyle.Render("Map:"), result.ReportPath)
	}
	for _, note := range result.Notes {
		fmt.Println(warnStyle.Render("• ") + note)
	}
}
