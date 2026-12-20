package cmd

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/wiyw/geohunt/internal/solvers"
	"github.com/wiyw/geohunt/internal/sysprobe"
	"github.com/wiyw/geohunt/internal/vision"
)

var benchCmd = &cobra.Command{
	Use:   "bench",
	Short: "Benchmark frame decode, VLM inference and Overpass latency",
	RunE:  runBench,
}

func runBench(cmd *cobra.Command, args []string) error {
	profile := sysprobe.Probe()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	fmt.Println(titleStyle.Render("geohunt bench") + subtleStyle.Render(" · "+profile.OS+"/"+profile.Arch))
	fmt.Println()

	rows := [][]string{}
	decodeMS, decodeFPS := benchDecode()
	rows = append(rows, []string{"frame decode (Go JPEG 1280x720)", fmt.Sprintf("%.2f ms", decodeMS), fmt.Sprintf("%.0f fps", decodeFPS)})

	host := flagOllamaHost
	if host == "" {
		host = "http://127.0.0.1:11434"
	}
	model := flagModel
	if model == "" {
		model = profile.DefaultModel
	}
	vlmResult, vlmDetail := benchVLM(ctx, host, model)
	rows = append(rows, []string{"VLM " + model, vlmResult, vlmDetail})

	if flagOffline {
		rows = append(rows, []string{"Overpass API", "skipped", "offline mode"})
	} else {
		osm := solvers.NewOSM(nil, false)
		start := time.Now()
		_, err := osm.Overpass(ctx, `[out:json][timeout:10];node["place"="city"](around:5000,52.5200,13.4050);out 1;`)
		latency := time.Since(start)
		if err != nil {
			rows = append(rows, []string{"Overpass API", "failed", truncateName(err.Error(), 60)})
		} else {
			rows = append(rows, []string{"Overpass API", latency.Round(time.Millisecond).String(), "ok"})
		}
	}

	fmt.Print(renderTable([]string{"BENCHMARK", "RESULT", "DETAIL"}, rows))
	fmt.Println()
	fmt.Println(accentStyle.Render("Recommended flags for this machine:"))
	fmt.Printf("  geohunt scan <input> --max-frames %d --model %s\n", profile.MaxFrames, profile.DefaultModel)
	if profile.Tier == 3 {
		fmt.Println(subtleStyle.Render("  Thin client: add --ollama-host http://<lan-host>:11434 to use a stronger VLM server."))
	}
	return nil
}

func benchDecode() (float64, float64) {
	const width, height = 1280, 720
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: uint8((x + y) / 4), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		return 0, 0
	}
	data := buf.Bytes()
	const runs = 8
	start := time.Now()
	for i := 0; i < runs; i++ {
		if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
			break
		}
	}
	elapsed := time.Since(start)
	ms := float64(elapsed.Microseconds()) / 1000 / runs
	if ms <= 0 {
		return 0, 0
	}
	return ms, 1000 / ms
}

func benchVLM(ctx context.Context, host, model string) (string, string) {
	client := vision.New(host, model)
	pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	err := client.Ping(pingCtx)
	cancel()
	if err != nil {
		return "unavailable", "start Ollama or pass --ollama-host"
	}
	dir, err := os.MkdirTemp("", "geohunt-bench-*")
	if err != nil {
		return "error", err.Error()
	}
	defer os.RemoveAll(dir)
	imgPath := filepath.Join(dir, "bench.jpg")
	img := image.NewRGBA(image.Rect(0, 0, 512, 384))
	for y := 0; y < 384; y++ {
		for x := 0; x < 512; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 128, A: 255})
		}
	}
	f, err := os.Create(imgPath)
	if err != nil {
		return "error", err.Error()
	}
	_ = jpeg.Encode(f, img, &jpeg.Options{Quality: 85})
	_ = f.Close()

	start := time.Now()
	_, stats, err := client.Generate(ctx, "Describe this image in one short sentence.", imgPath)
	elapsed := time.Since(start)
	if err != nil {
		return "error", truncateName(err.Error(), 60)
	}
	if stats.TokensPerSecond > 0 {
		return fmt.Sprintf("%.1f tok/s", stats.TokensPerSecond),
			fmt.Sprintf("%d tokens in %s", stats.EvalCount, stats.EvalDuration.Round(time.Millisecond))
	}
	return elapsed.Round(time.Millisecond).String(), "server gave no token statistics"
}
