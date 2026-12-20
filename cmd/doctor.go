package cmd

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/wiyw/geohunt/internal/store"
	"github.com/wiyw/geohunt/internal/sysprobe"
)

var doctorCmd = &cobra.Command{
	Use:   "doctor",
	Short: "Show hardware tier, external tools and local servers",
	RunE:  runDoctor,
}

func runDoctor(cmd *cobra.Command, args []string) error {
	profile := sysprobe.Probe()
	fmt.Println(titleStyle.Render("geohunt doctor") + subtleStyle.Render(fmt.Sprintf("  v%s (%s)", appVersion, appCommit)))
	fmt.Println()

	gpuNames := make([]string, 0, len(profile.GPUs))
	for _, gpu := range profile.GPUs {
		gpuNames = append(gpuNames, fmt.Sprintf("%s [%s]", gpu.Name, gpu.Backend))
	}
	fmt.Print(renderTable([]string{"PROPERTY", "VALUE"}, [][]string{
		{"OS / Arch", profile.OS + "/" + profile.Arch},
		{"CPUs", fmt.Sprintf("%d", profile.CPUs)},
		{"RAM", fmt.Sprintf("%d GB", profile.RAMGB)},
		{"GPU", strings.Join(gpuNames, ", ")},
		{"Hardware tier", fmt.Sprintf("%d · %s", profile.Tier, profile.TierName)},
		{"Default model", profile.DefaultModel},
		{"Frame budget", fmt.Sprintf("%d frames @ %dpx", profile.MaxFrames, profile.MaxDim)},
		{"Database", databasePath()},
	}))
	fmt.Println()

	toolRows := make([][]string, 0, len(sysprobe.KnownTools))
	for _, name := range sysprobe.KnownTools {
		status := "missing"
		detail := "optional"
		if path, ok := profile.ToolPath(name); ok {
			status = "found"
			detail = path
		} else {
			switch name {
			case "ffmpeg", "ffprobe":
				detail = "video frame extraction disabled without it"
			case "tesseract":
				detail = "CPU OCR disabled without it"
			case "exiftool":
				detail = "falling back to pure-Go EXIF"
			case "yt-dlp":
				detail = "URL inputs disabled without it"
			case "vips":
				detail = "no 2x2 sign tiling or HEIC decode"
			case "ollama":
				detail = "can still use --ollama-host"
			case "tachyon":
				detail = "using public Overpass instead"
			}
		}
		toolRows = append(toolRows, []string{name, status, detail})
	}
	fmt.Println(titleStyle.Render("External tools"))
	fmt.Print(renderTable([]string{"TOOL", "STATUS", "DETAIL"}, toolRows))
	fmt.Println()

	servers := []struct{ Name, Addr string }{
		{"Ollama", "127.0.0.1:11434"},
		{"LM Studio", "127.0.0.1:1234"},
		{"Tachyon", "127.0.0.1:8789"},
	}
	serverRows := make([][]string, 0, len(servers))
	for _, server := range servers {
		state := "stopped"
		if sysprobe.CheckServer(server.Addr, 250*time.Millisecond) {
			state = "running"
		}
		serverRows = append(serverRows, []string{server.Name, server.Addr, state})
	}
	fmt.Println(titleStyle.Render("Local servers"))
	fmt.Print(renderTable([]string{"SERVER", "ADDRESS", "STATE"}, serverRows))

	if len(profile.Notes) > 0 {
		fmt.Println()
		for _, note := range profile.Notes {
			fmt.Println(warnStyle.Render("• ") + note)
		}
	}
	fmt.Printf("\n%s geohunt scan <file-or-url> --open\n", accentStyle.Render("Next:"))
	return nil
}

func databasePath() string {
	if path, err := store.DefaultPath(); err == nil {
		return path
	}
	return "unavailable"
}
