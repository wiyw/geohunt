package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/wiyw/geohunt/internal/adsb"
	"github.com/wiyw/geohunt/internal/flyover"
	"github.com/wiyw/geohunt/internal/pipeline"
	"github.com/wiyw/geohunt/internal/report"
)

var (
	flyoverAudio string
	flyoverTime  string
	flyoverADSB  []string
	flyoverBBox  string
	flyoverGrid  float64
	flyoverOpen  bool
)

var flyoverCmd = &cobra.Command{
	Use:   "flyover",
	Short: "Locate a recording from aircraft Doppler curves and ADS-B history",
	Long: `Measure the Doppler curves of aircraft hidden in a recording and match them
against historical ADS-B tracks to rank ground positions.

The audio gives each flyover's speed, closest-approach slant distance and the
moment it passed. With the recording's start time and an ADS-B archive, the
command votes for every grid position that would have heard those curves,
applies a silence constraint, and refines the best points.

ADS-B archives are read locally: JSONL records, tar1090/dump1090
aircraft.json, OpenSky /states/all responses, {"tracks": [...]} documents or
CSV with a header. Use public archives for the recording's day and region.
The recording time (--time) must be known for the search; without it the
command only measures the events.`,
	RunE: runFlyover,
}

func init() {
	flyoverCmd.Flags().StringVar(&flyoverAudio, "audio", "", "recording (video or audio file) to measure")
	flyoverCmd.Flags().StringVar(&flyoverTime, "time", "", "UTC start time of the recording, RFC3339 (needed to locate)")
	flyoverCmd.Flags().StringSliceVar(&flyoverADSB, "adsb", nil, "ADS-B archive file(s)")
	flyoverCmd.Flags().StringVar(&flyoverBBox, "bbox", "", "search box minLat,minLon,maxLat,maxLon (default: the tracks' extent)")
	flyoverCmd.Flags().Float64Var(&flyoverGrid, "grid", 200, "candidate grid spacing in meters")
	flyoverCmd.Flags().BoolVar(&flyoverOpen, "open", false, "open the candidate map in the browser")
	rootCmd.AddCommand(flyoverCmd)
}

func runFlyover(cmd *cobra.Command, args []string) error {
	if strings.TrimSpace(flyoverAudio) == "" {
		return fmt.Errorf("--audio is required")
	}
	var recordingStart time.Time
	if flyoverTime != "" {
		parsed, err := parseWhen(flyoverTime)
		if err != nil {
			return fmt.Errorf("--time: %w", err)
		}
		recordingStart = parsed
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	fmt.Fprintln(os.Stderr, subtleStyle.Render("measuring aircraft Doppler events…"))
	events, _, err := flyover.Measure(ctx, flyoverAudio, flyover.MeasureOptions{RecordingStart: recordingStart})
	if err != nil {
		return err
	}
	if len(events) == 0 {
		return fmt.Errorf("no aircraft Doppler event measured: the recording needs a clear tonal flyover (propeller, siren or horn)")
	}

	eventRows := make([][]string, 0, len(events))
	for i, event := range events {
		when := "unknown"
		if !event.Time.IsZero() {
			when = event.Time.UTC().Format("15:04:05")
		}
		eventRows = append(eventRows, []string{
			fmt.Sprintf("%d", i+1), when,
			fmt.Sprintf("%.1f m/s", event.Speed),
			fmt.Sprintf("%.0f m", event.SlantDistance),
			fmt.Sprintf("%.0f%%", event.Confidence*100),
		})
	}
	fmt.Print(renderTable([]string{"EVENT", "CPA TIME", "SPEED", "CPA SLANT", "CONF"}, eventRows))

	if len(flyoverADSB) == 0 {
		if flagJSON {
			encoder := json.NewEncoder(os.Stdout)
			encoder.SetIndent("", "  ")
			return encoder.Encode(map[string]any{"events": events})
		}
		fmt.Println()
		fmt.Println(subtleStyle.Render("Add --adsb <archive> (JSONL, tar1090 aircraft.json, OpenSky states or CSV) to search for the location."))
		return nil
	}
	if recordingStart.IsZero() {
		return fmt.Errorf("--time is required to search ADS-B: give the recording start time in RFC3339, e.g. 2026-09-08T20:40:00Z")
	}

	tracks, err := adsb.LoadFiles(flyoverADSB)
	if err != nil {
		return err
	}
	if len(tracks) == 0 {
		return fmt.Errorf("no ADS-B tracks loaded from %s", strings.Join(flyoverADSB, ", "))
	}

	var bounds flyover.Bounds
	if flyoverBBox != "" {
		parts := strings.Split(flyoverBBox, ",")
		if len(parts) != 4 {
			return fmt.Errorf("--bbox wants minLat,minLon,maxLat,maxLon")
		}
		values := make([]float64, 4)
		for i, part := range parts {
			v, err := strconv.ParseFloat(strings.TrimSpace(part), 64)
			if err != nil {
				return fmt.Errorf("--bbox: %q is not a number", part)
			}
			values[i] = v
		}
		bounds = flyover.Bounds{MinLat: values[0], MinLon: values[1], MaxLat: values[2], MaxLon: values[3]}
	}

	result := flyover.Search(tracks, events, flyover.Options{
		Bounds:     bounds,
		GridMeters: flyoverGrid,
		Refine:     true,
	})

	if flagJSON {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(map[string]any{"events": events, "search": result})
	}

	fmt.Println()
	if len(result.Candidates) == 0 {
		fmt.Println(warnStyle.Render("No location matched the measured events."))
	} else {
		rows := make([][]string, 0, len(result.Candidates))
		for i, candidate := range result.Candidates {
			rows = append(rows, []string{
				fmt.Sprintf("%d", i+1),
				fmt.Sprintf("%.2f", candidate.Score),
				fmt.Sprintf("%.5f, %.5f", candidate.Lat, candidate.Lng),
				fmt.Sprintf("%d/%d", candidate.Events, len(events)),
				truncateName(strings.Join(candidate.Flights, ", "), 24),
			})
		}
		fmt.Print(renderTable([]string{"#", "SCORE", "COORDINATES", "EVENTS", "FLIGHTS"}, rows))
		top := result.Candidates[0]
		fmt.Printf("\n%s %s\n", accentStyle.Render("Maps:"), report.MapsURL(top.Lat, top.Lng))
	}
	for _, note := range result.Notes {
		fmt.Println(warnStyle.Render("• ") + note)
	}

	reportPath := filepath.Join(pipeline.ReportDir(), fmt.Sprintf("flyover-%s.html", time.Now().Format("20060102-150405")))
	data := report.Data{
		Input:       flyoverAudio,
		GeneratedAt: time.Now(),
		Model:       "ADS-B Doppler search",
		Notes:       result.Notes,
	}
	for i, candidate := range result.Candidates {
		data.Candidates = append(data.Candidates, report.Candidate{
			Name:       fmt.Sprintf("Flyover candidate %d", i+1),
			Lat:        candidate.Lat,
			Lng:        candidate.Lng,
			Confidence: math.Min(0.95, candidate.Score/float64(max(1, len(events)))),
			Source:     "adsb",
			Reasoning: fmt.Sprintf("score %.2f · %d event(s) · flights %s · mean ring error %.0f m",
				candidate.Score, candidate.Events, strings.Join(candidate.Flights, ", "), candidate.DistanceError),
		})
	}
	if err := report.Generate(reportPath, data); err == nil {
		fmt.Printf("%s %s\n", accentStyle.Render("Map:"), reportPath)
		if flyoverOpen {
			if err := report.OpenBrowser(reportPath); err != nil {
				fmt.Fprintln(os.Stderr, warnStyle.Render("could not open the map: ")+err.Error())
			}
		}
	}
	return nil
}

func parseWhen(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("want an RFC3339 timestamp like 2026-09-08T20:40:00Z")
}
