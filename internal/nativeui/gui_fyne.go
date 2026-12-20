//go:build gui

package nativeui

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"net/url"
	"runtime"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/wiyw/geohunt/internal/picker"
	"github.com/wiyw/geohunt/internal/pipeline"
	"github.com/wiyw/geohunt/internal/report"
	"github.com/wiyw/geohunt/internal/solvers"
)

// geohuntTheme keeps Fyne's native look and only swaps the accent colour.
type geohuntTheme struct{}

func (geohuntTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	if name == theme.ColorNamePrimary {
		if variant == theme.VariantDark {
			return color.NRGBA{R: 79, G: 209, B: 181, A: 255}
		}
		return color.NRGBA{R: 14, G: 107, B: 92, A: 255}
	}
	return theme.DefaultTheme().Color(name, variant)
}

func (geohuntTheme) Font(style fyne.TextStyle) fyne.Resource {
	return theme.DefaultTheme().Font(style)
}

func (geohuntTheme) Icon(name fyne.ThemeIconName) fyne.Resource {
	return theme.DefaultTheme().Icon(name)
}

func (geohuntTheme) Size(name fyne.ThemeSizeName) float32 {
	return theme.DefaultTheme().Size(name)
}

type desktop struct {
	app    fyne.App
	window fyne.Window
	opts   Options

	input       *widget.Entry
	picked      []string
	pickedLabel *widget.Label
	offline     *widget.Check
	ocr         *widget.Check
	weather     *widget.Check
	model       *widget.Entry
	host        *widget.Entry
	frames      *widget.Entry

	runButton     *widget.Button
	progress      *widget.ProgressBar
	progressLabel *widget.Label

	activityLines []string
	activity      *widget.List

	candidatesBox *fyne.Container
	reportButton  *widget.Button
	reportPath    string

	historyBox *fyne.Container
	scanning   bool
}

// Run opens the desktop window and blocks until it is closed.
func Run(opts Options) error {
	d := &desktop{opts: opts}
	d.app = app.NewWithID("dev.geohunt.app")
	d.app.Settings().SetTheme(geohuntTheme{})
	d.window = d.app.NewWindow("geohunt")
	d.build()
	d.window.Resize(fyne.NewSize(1180, 780))
	d.window.ShowAndRun()
	return nil
}

func (d *desktop) build() {
	profile := d.opts.Profile

	title := widget.NewLabelWithStyle("geohunt", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	tagline := widget.NewLabel("local geolocation console · zero API keys")
	tagline.Importance = widget.LowImportance
	profileChip := widget.NewLabel(fmt.Sprintf("tier %d · %d GB RAM · %s · %s/%s",
		profile.Tier, profile.RAMGB, profile.DefaultModel, profile.OS, profile.Arch))
	profileChip.Importance = widget.LowImportance
	header := container.NewBorder(nil, nil,
		container.NewHBox(title, tagline), profileChip)

	d.input = widget.NewMultiLineEntry()
	d.input.SetPlaceHolder("photo.jpg or https://example.com/video (one per line)")
	d.input.Wrapping = fyne.TextWrapWord
	d.input.SetMinRowsVisible(3)

	d.pickedLabel = widget.NewLabel("No files picked yet.")
	d.pickedLabel.Importance = widget.LowImportance
	d.pickedLabel.Wrapping = fyne.TextWrapWord

	filesButton := widget.NewButtonWithIcon("Files…", theme.FolderOpenIcon(), func() { d.pick("files") })
	photosButton := widget.NewButtonWithIcon("Photos…", theme.MediaPhotoIcon(), func() { d.pick("photos") })
	if runtime.GOOS != "darwin" {
		photosButton.Disable()
	}
	clearButton := widget.NewButton("Clear picked", func() {
		d.picked = nil
		d.updatePickedLabel()
	})

	d.offline = widget.NewCheck("Offline mode", func(on bool) {
		if on {
			d.weather.SetChecked(false)
		}
	})
	d.offline.SetChecked(d.opts.Offline)
	d.ocr = widget.NewCheck("OCR", nil)
	d.ocr.SetChecked(d.opts.OCR)
	d.weather = widget.NewCheck("Weather check", nil)
	d.weather.SetChecked(d.opts.Weather)

	d.model = widget.NewEntry()
	d.model.SetPlaceHolder("hardware default")
	d.model.SetText(d.opts.Model)
	d.host = widget.NewEntry()
	d.host.SetPlaceHolder("http://127.0.0.1:11434")
	d.host.SetText(d.opts.OllamaHost)
	d.frames = widget.NewEntry()
	d.frames.SetPlaceHolder("hardware default")
	if d.opts.MaxFrames > 0 {
		d.frames.SetText(strconv.Itoa(d.opts.MaxFrames))
	}
	advanced := widget.NewAccordion(widget.NewAccordionItem("Model and server",
		widget.NewForm(
			widget.NewFormItem("Vision model", d.model),
			widget.NewFormItem("Ollama / OpenAI host", d.host),
			widget.NewFormItem("Max frames", d.frames),
		)))

	d.runButton = widget.NewButtonWithIcon("Run scan", theme.MediaPlayIcon(), d.startScan)
	d.runButton.Importance = widget.HighImportance
	d.progress = widget.NewProgressBar()
	d.progress.Min, d.progress.Max = 0, 1
	d.progressLabel = widget.NewLabel("idle")
	d.progressLabel.Importance = widget.LowImportance

	d.activityLines = []string{"Ready. Add media or a URL, then run a scan."}
	d.activity = widget.NewList(
		func() int { return len(d.activityLines) },
		func() fyne.CanvasObject {
			label := widget.NewLabel("")
			label.TextStyle = fyne.TextStyle{Monospace: true}
			label.Truncation = fyne.TextTruncateEllipsis
			return label
		},
		func(id widget.ListItemID, obj fyne.CanvasObject) {
			if id < 0 || id >= len(d.activityLines) {
				return
			}
			obj.(*widget.Label).SetText(d.activityLines[id])
		},
	)

	d.reportButton = widget.NewButtonWithIcon("Open report", theme.DocumentIcon(), func() {
		if d.reportPath != "" {
			_ = report.OpenBrowser(d.reportPath)
		}
	})
	d.reportButton.Disable()
	d.candidatesBox = container.NewVBox(
		widget.NewLabel("Ranked places appear here when a scan finishes."))
	bottomTabs := container.NewAppTabs(
		container.NewTabItem("Candidates", container.NewVScroll(d.candidatesBox)),
		container.NewTabItem("History", d.historyTab()),
	)

	activityHead := container.NewHBox(
		widget.NewLabelWithStyle("Activity", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		d.progressLabel,
	)
	activityPane := container.NewBorder(
		container.NewVBox(activityHead, d.progress), nil, nil, nil, d.activity)
	resultsHead := container.NewHBox(
		widget.NewLabelWithStyle("Results", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		d.reportButton,
	)
	resultsPane := container.NewBorder(resultsHead, nil, nil, nil, bottomTabs)

	right := container.NewVSplit(activityPane, resultsPane)
	right.SetOffset(0.36)

	form := container.NewVBox(
		widget.NewLabelWithStyle("New scan", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		widget.NewLabel("Add media or a URL, choose what to use, then run."),
		d.input,
		container.NewHBox(filesButton, photosButton, clearButton),
		d.pickedLabel,
		widget.NewSeparator(),
		d.offline,
		d.ocr,
		d.weather,
		advanced,
		d.runButton,
	)
	left := container.NewVScroll(form)
	left.SetMinSize(fyne.NewSize(360, 0))
	split := container.NewHSplit(left, right)
	split.SetOffset(0.30)

	d.window.SetContent(container.NewBorder(
		container.NewVBox(header, widget.NewSeparator()), nil, nil, nil, split))
	d.window.SetOnDropped(func(_ fyne.Position, uris []fyne.URI) {
		for _, uri := range uris {
			if uri.Scheme() == "file" {
				d.picked = append(d.picked, uri.Path())
			}
		}
		d.updatePickedLabel()
	})
	d.loadHistory()
}

func (d *desktop) historyTab() fyne.CanvasObject {
	d.historyBox = container.NewVBox()
	return container.NewVScroll(d.historyBox)
}

func (d *desktop) pick(source string) {
	go func() {
		paths, err := picker.PickFiles(context.Background(), source)
		fyne.Do(func() {
			if err != nil {
				if !errors.Is(err, picker.ErrCancelled) {
					d.appendActivity("Picker: " + err.Error())
				}
				return
			}
			d.picked = append(d.picked, paths...)
			d.updatePickedLabel()
		})
	}()
}

func (d *desktop) updatePickedLabel() {
	if len(d.picked) == 0 {
		d.pickedLabel.SetText("No files picked yet.")
		return
	}
	lines := make([]string, len(d.picked))
	for i, path := range d.picked {
		lines[i] = "· " + path
	}
	d.pickedLabel.SetText(fmt.Sprintf("%d file(s) picked:\n%s", len(d.picked), strings.Join(lines, "\n")))
}

func (d *desktop) startScan() {
	if d.scanning {
		return
	}
	inputs := splitLines(d.input.Text)
	inputs = append(inputs, d.picked...)
	inputs = dedupe(inputs)
	if len(inputs) == 0 {
		d.appendActivity("Add a file or URL first.")
		return
	}
	d.scanning = true
	d.runButton.Disable()
	d.reportButton.Disable()
	d.reportPath = ""
	d.progress.SetValue(0)
	d.activityLines = nil
	d.activity.Refresh()
	d.appendActivity("Scanning " + strings.Join(inputs, ", "))

	opts := pipeline.Options{
		Inputs:     inputs,
		Offline:    d.offline.Checked,
		UseOCR:     d.ocr.Checked,
		UseWeather: d.weather.Checked && !d.offline.Checked,
		UseTachyon: true,
		MaxFrames:  parsePositiveInt(d.frames.Text),
		Model:      strings.TrimSpace(d.model.Text),
		OllamaHost: strings.TrimSpace(d.host.Text),
		Profile:    d.opts.Profile,
	}
	st := d.opts.Store
	go func() {
		runner := pipeline.New(opts, func(event pipeline.Event) {
			fyne.Do(func() {
				d.progress.SetValue(event.Progress)
				d.progressLabel.SetText(fmt.Sprintf("%.0f%% · %s", event.Progress*100, event.Stage))
				d.appendActivity(fmt.Sprintf("%-9s %s", event.Stage, event.Message))
			})
		}, st)
		result, err := runner.Run(context.Background())
		fyne.Do(func() {
			d.scanning = false
			d.runButton.Enable()
			d.progress.SetValue(1)
			if err != nil {
				d.progressLabel.SetText("failed")
				d.appendActivity("Error: " + err.Error())
				return
			}
			d.progressLabel.SetText("done")
			d.showResult(result)
			d.loadHistory()
		})
	}()
}

func (d *desktop) showResult(result *pipeline.Result) {
	d.candidatesBox.RemoveAll()
	d.reportPath = result.ReportPath
	if d.reportPath != "" {
		d.reportButton.Enable()
	}
	if len(result.Candidates) == 0 {
		d.candidatesBox.Add(widget.NewLabel(
			"No coordinates derived. Try a VLM, OCR with a readable phone number, or a GPS-tagged file."))
	}
	for i, candidate := range result.Candidates {
		candidate := candidate
		subtitle := fmt.Sprintf("%.0f%% · %.5f, %.5f · %s",
			candidate.Confidence*100, candidate.Lat, candidate.Lng, candidate.Source)
		if candidate.RadiusMeters > 0 {
			subtitle += " · " + solvers.FormatRadius(candidate.RadiusMeters)
		}
		links := container.NewHBox(
			widget.NewButton("Maps", func() { openURL(report.MapsURL(candidate.Lat, candidate.Lng)) }),
			widget.NewButton("Street View", func() { openURL(report.StreetViewURL(candidate.Lat, candidate.Lng)) }),
			widget.NewButton("OSM", func() { openURL(report.OSMURL(candidate.Lat, candidate.Lng)) }),
		)
		body := container.NewVBox(widget.NewLabel(candidate.Reasoning), links)
		d.candidatesBox.Add(widget.NewCard(fmt.Sprintf("%d. %s", i+1, candidate.Name), subtitle, body))
	}
	d.candidatesBox.Refresh()
}

func (d *desktop) loadHistory() {
	if d.historyBox == nil {
		return
	}
	d.historyBox.RemoveAll()
	if d.opts.Store == nil {
		d.historyBox.Add(widget.NewLabel("History database unavailable."))
		d.historyBox.Refresh()
		return
	}
	records, err := d.opts.Store.RecentScans(30)
	if err != nil {
		d.historyBox.Add(widget.NewLabel("Could not read history: " + err.Error()))
		d.historyBox.Refresh()
		return
	}
	if len(records) == 0 {
		d.historyBox.Add(widget.NewLabel("No scans yet."))
	}
	for _, rec := range records {
		rec := rec
		label := fmt.Sprintf("%s · %s · tier %d · %d candidate(s)",
			rec.StartedAt.Format("2006-01-02 15:04"), truncate(rec.Input, 52), rec.Tier, rec.CandidateCount)
		if rec.TopCandidate != "" {
			label += " · " + truncate(rec.TopCandidate, 32)
		}
		button := widget.NewButton(label, func() {
			switch {
			case rec.ReportPath != "":
				_ = report.OpenBrowser(rec.ReportPath)
			case rec.TopLat != 0 || rec.TopLng != 0:
				openURL(report.MapsURL(rec.TopLat, rec.TopLng))
			}
		})
		button.Alignment = widget.ButtonAlignLeading
		d.historyBox.Add(button)
	}
	d.historyBox.Refresh()
}

func (d *desktop) appendActivity(line string) {
	d.activityLines = append(d.activityLines, line)
	if len(d.activityLines) > 400 {
		d.activityLines = d.activityLines[len(d.activityLines)-400:]
	}
	d.activity.Refresh()
	d.activity.ScrollToBottom()
}

func openURL(raw string) {
	u, err := url.Parse(raw)
	if err != nil {
		return
	}
	_ = fyne.CurrentApp().OpenURL(u)
}

func splitLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func dedupe(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func parsePositiveInt(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func truncate(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n-1]) + "…"
}
