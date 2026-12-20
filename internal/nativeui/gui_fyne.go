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
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/wiyw/geohunt/internal/picker"
	"github.com/wiyw/geohunt/internal/pipeline"
	"github.com/wiyw/geohunt/internal/report"
	"github.com/wiyw/geohunt/internal/solvers"
	"github.com/wiyw/geohunt/internal/store"
)

// geohuntTheme keeps Fyne's native widgets but gives them geohunt's palette:
// warm paper surfaces, ink text and a deep teal accent (mint in dark mode).
type geohuntTheme struct{ fyne.Theme }

func (t geohuntTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	dark := variant == theme.VariantDark
	pick := func(light, night string) color.Color {
		if dark {
			return hexColor(night)
		}
		return hexColor(light)
	}
	switch name {
	case theme.ColorNameBackground:
		return pick("#f6f4ef", "#12140f")
	case theme.ColorNameHeaderBackground:
		return pick("#efece3", "#191c15")
	case theme.ColorNameForeground:
		return pick("#1c1b17", "#ece9df")
	case theme.ColorNamePrimary:
		return pick("#0e6b5c", "#4fd1b5")
	case theme.ColorNameForegroundOnPrimary:
		return pick("#fffdf8", "#10231e")
	case theme.ColorNameButton:
		return pick("#fffdf8", "#20241b")
	case theme.ColorNameDisabledButton:
		return pick("#e8e4da", "#232720")
	case theme.ColorNameDisabled:
		return pick("#a8a294", "#6d6a5f")
	case theme.ColorNameInputBackground:
		return pick("#fffdf8", "#1a1e16")
	case theme.ColorNameInputBorder:
		return pick("#d7d0bf", "#333a2c")
	case theme.ColorNamePlaceHolder:
		return pick("#8a8477", "#7f7b6e")
	case theme.ColorNameSeparator:
		return pick("#ddd7c8", "#2b3025")
	case theme.ColorNameSelection:
		return pick("#cfe8e1", "#1f453c")
	case theme.ColorNameHover:
		return pick("#ece7db", "#23281e")
	case theme.ColorNamePressed:
		return pick("#e2dccd", "#2a3024")
	case theme.ColorNameFocus:
		return pick("#0e6b5c", "#4fd1b5")
	case theme.ColorNameScrollBar:
		return pick("#c6bfae", "#3c4234")
	case theme.ColorNameScrollBarBackground:
		return pick("#efece3", "#191c15")
	case theme.ColorNameSuccess:
		return pick("#1a7f37", "#3fb950")
	case theme.ColorNameWarning:
		return pick("#9a6700", "#d29922")
	case theme.ColorNameError:
		return pick("#cf222e", "#f85149")
	case theme.ColorNameHyperlink:
		return pick("#0969da", "#58a6ff")
	case theme.ColorNameShadow:
		return color.NRGBA{A: 24}
	}
	return t.Theme.Color(name, variant)
}

func (t geohuntTheme) Size(name fyne.ThemeSizeName) float32 {
	switch name {
	case theme.SizeNamePadding:
		return 6
	case theme.SizeNameInnerPadding:
		return 5
	case theme.SizeNameText:
		return 14
	case theme.SizeNameHeadingText:
		return 24
	case theme.SizeNameSubHeadingText:
		return 17
	case theme.SizeNameCaptionText:
		return 11
	case theme.SizeNameInputRadius:
		return 8
	case theme.SizeNameSelectionRadius:
		return 6
	case theme.SizeNameInputBorder:
		return 1
	}
	return t.Theme.Size(name)
}

func hexColor(value string) color.Color {
	value = strings.TrimPrefix(value, "#")
	parsed, err := strconv.ParseUint(value, 16, 32)
	if err != nil {
		return color.Transparent
	}
	return color.NRGBA{R: uint8(parsed >> 16), G: uint8(parsed >> 8), B: uint8(parsed), A: 255}
}

type activityEntry struct {
	stage   string
	message string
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
	level       *widget.RadioGroup
	model       *widget.Entry
	host        *widget.Entry
	frames      *widget.Entry

	runButton     *widget.Button
	progress      *widget.ProgressBar
	progressLabel *widget.Label

	activityEntries []activityEntry
	activity        *widget.List

	candidatesBox *fyne.Container
	detailsBox    *fyne.Container
	reportButton  *widget.Button
	reportPath    string

	historyBox   *fyne.Container
	mapView      *tileMap
	mapSelection *widget.Label
	candidates   []report.Candidate
	scanning     bool
}

// Run opens the desktop window and blocks until it is closed.
func Run(opts Options) error {
	d := &desktop{opts: opts}
	d.app = app.NewWithID("dev.geohunt.app")
	d.app.Settings().SetTheme(geohuntTheme{theme.DefaultTheme()})
	d.window = d.app.NewWindow("geohunt")
	d.build()
	d.window.Resize(fyne.NewSize(1180, 800))
	d.window.CenterOnScreen()
	d.window.ShowAndRun()
	return nil
}

func (d *desktop) build() {
	profile := d.opts.Profile

	brand := widget.NewLabelWithStyle("geohunt", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	brand.SizeName = theme.SizeNameHeadingText
	tagline := widget.NewLabel("local geolocation console · zero API keys")
	tagline.Importance = widget.LowImportance
	headerLeft := container.NewVBox(brand, tagline)
	headerRight := container.NewHBox(
		chip(fmt.Sprintf("tier %d", profile.Tier), false),
		chip(fmt.Sprintf("%d GB RAM", profile.RAMGB), false),
		chip(profile.DefaultModel, true),
	)
	header := container.NewBorder(nil, nil, headerLeft, headerRight)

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
	clearButton := widget.NewButtonWithIcon("Clear", theme.ContentClearIcon(), func() {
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

	d.level = widget.NewRadioGroup([]string{"Max", "Balanced", "Fast"}, nil)
	d.level.Horizontal = true
	switch strings.ToLower(strings.TrimSpace(d.opts.Level)) {
	case "balanced":
		d.level.SetSelected("Balanced")
	case "fast":
		d.level.SetSelected("Fast")
	default:
		d.level.SetSelected("Max")
	}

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

	d.activityEntries = []activityEntry{{"ready", "Add media or a URL, then run a scan."}}
	d.activity = widget.NewList(
		func() int { return len(d.activityEntries) },
		func() fyne.CanvasObject {
			label := widget.NewLabel("")
			label.TextStyle = fyne.TextStyle{Monospace: true}
			label.Truncation = fyne.TextTruncateEllipsis
			return label
		},
		func(id widget.ListItemID, obj fyne.CanvasObject) {
			if id < 0 || id >= len(d.activityEntries) {
				return
			}
			entry := d.activityEntries[id]
			label := obj.(*widget.Label)
			label.SetText(fmt.Sprintf("%-9s %s", entry.stage, entry.message))
			label.Importance = stageImportance(entry.stage)
		},
	)

	d.reportButton = widget.NewButtonWithIcon("Open report", theme.DocumentIcon(), func() {
		if d.reportPath != "" {
			_ = report.OpenBrowser(d.reportPath)
		}
	})
	d.reportButton.Disable()
	emptyCandidates := widget.NewLabel("No scan yet. Add media on the left and press Run scan - ranked places appear here.")
	emptyCandidates.Wrapping = fyne.TextWrapWord
	emptyCandidates.Importance = widget.LowImportance
	emptyPick := widget.NewButtonWithIcon("Pick files…", theme.FolderOpenIcon(), func() { d.pick("files") })
	d.candidatesBox = container.NewVBox(emptyCandidates, emptyPick)
	d.detailsBox = container.NewVBox(
		widget.NewLabel("Metadata, the model's analysis, OCR text and notes appear here after a scan."))
	d.mapView = newTileMap()
	d.mapSelection = widget.NewLabel("Click a pin to see its candidate.")
	d.mapSelection.Importance = widget.LowImportance
	d.mapSelection.Truncation = fyne.TextTruncateEllipsis
	d.mapView.SetOnPinTapped(func(index int) {
		if index < 0 || index >= len(d.candidates) {
			return
		}
		candidate := d.candidates[index]
		d.mapSelection.SetText(fmt.Sprintf("%d. %s · %.5f, %.5f · %.0f%% · %s",
			index+1, candidate.Name, candidate.Lat, candidate.Lng,
			candidate.Confidence*100, candidate.Source))
		d.mapView.CenterOn(candidate.Lat, candidate.Lng)
	})
	mapControls := container.NewHBox(
		widget.NewButtonWithIcon("Zoom in", theme.ZoomInIcon(), d.mapView.ZoomIn),
		widget.NewButtonWithIcon("Zoom out", theme.ZoomOutIcon(), d.mapView.ZoomOut),
		widget.NewButtonWithIcon("Fit pins", theme.ZoomFitIcon(), d.mapView.FitPins),
		layout.NewSpacer(),
		widget.NewLabel("© OpenStreetMap contributors"),
	)
	mapFooter := container.NewVBox(mapControls, d.mapSelection)
	bottomTabs := container.NewAppTabs(
		container.NewTabItemWithIcon("Candidates", theme.ListIcon(), container.NewVScroll(d.candidatesBox)),
		container.NewTabItemWithIcon("Map", theme.ZoomFitIcon(), container.NewBorder(nil, mapFooter, nil, nil, d.mapView)),
		container.NewTabItemWithIcon("Details", theme.InfoIcon(), container.NewVScroll(d.detailsBox)),
		container.NewTabItemWithIcon("History", theme.HistoryIcon(), d.historyTab()),
	)

	scanCard := widget.NewCard("New scan", "Images, videos or URLs. Everything stays on this machine.",
		container.NewVBox(
			d.input,
			container.NewHBox(filesButton, photosButton, clearButton),
			d.pickedLabel,
			widget.NewSeparator(),
			d.offline,
			d.ocr,
			d.weather,
			widget.NewLabel("Effort level"),
			d.level,
			advanced,
			d.runButton,
		))
	left := container.NewVScroll(scanCard)
	left.SetMinSize(fyne.NewSize(370, 0))

	activityHead := container.NewHBox(
		widget.NewLabelWithStyle("Activity", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		layout.NewSpacer(),
		d.progressLabel,
	)
	activityPane := container.NewBorder(
		container.NewVBox(activityHead, d.progress), nil, nil, nil, d.activity)
	resultsHead := container.NewHBox(
		widget.NewLabelWithStyle("Results", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		layout.NewSpacer(),
		d.reportButton,
	)
	resultsPane := container.NewBorder(resultsHead, nil, nil, nil, bottomTabs)
	right := container.NewVSplit(activityPane, resultsPane)
	right.SetOffset(0.34)

	split := container.NewHSplit(left, right)
	split.SetOffset(0.31)

	footer := container.NewHBox(
		widget.NewLabelWithStyle("Local only", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		widget.NewLabel("coordinates are ranked evidence, not ground truth"),
		layout.NewSpacer(),
		widget.NewLabel(databaseLabel()),
	)
	for _, obj := range footer.Objects {
		if label, ok := obj.(*widget.Label); ok && label.Text != "Local only" {
			label.Importance = widget.LowImportance
		}
	}

	d.window.SetContent(container.NewBorder(
		container.NewVBox(header, widget.NewSeparator()),
		container.NewVBox(widget.NewSeparator(), footer),
		nil, nil, container.NewPadded(split)))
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

func databaseLabel() string {
	if path, err := store.DefaultPath(); err == nil {
		return truncate(path, 58)
	}
	return "history unavailable"
}

// chip is a small rounded label used for machine facts in the header.
func chip(text string, accent bool) fyne.CanvasObject {
	label := widget.NewLabel(text)
	label.Alignment = fyne.TextAlignCenter
	label.TextStyle = fyne.TextStyle{Bold: accent}
	if accent {
		label.Importance = widget.HighImportance
	} else {
		label.Importance = widget.MediumImportance
	}
	bg := canvas.NewRectangle(theme.Color(theme.ColorNameInputBackground))
	bg.CornerRadius = 9
	bg.StrokeColor = theme.Color(theme.ColorNameSeparator)
	bg.StrokeWidth = 1
	height := float32(30)
	width := label.MinSize().Width + 24
	bg.SetMinSize(fyne.NewSize(width, height))
	return container.NewStack(bg, container.NewCenter(label))
}

func stageImportance(stage string) widget.Importance {
	switch stage {
	case "done":
		return widget.SuccessImportance
	case "error":
		return widget.DangerImportance
	default:
		return widget.MediumImportance
	}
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
					d.appendActivity("picker", err.Error())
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
	d.pickedLabel.Refresh()
}

func (d *desktop) startScan() {
	if d.scanning {
		return
	}
	inputs := splitLines(d.input.Text)
	inputs = append(inputs, d.picked...)
	inputs = dedupe(inputs)
	if len(inputs) == 0 {
		d.appendActivity("ready", "Add a file or URL first.")
		return
	}
	d.scanning = true
	d.runButton.Disable()
	d.reportButton.Disable()
	d.reportPath = ""
	d.progress.SetValue(0)
	d.activityEntries = nil
	d.activity.Refresh()
	if d.mapView != nil {
		d.mapView.SetPins(nil)
	}
	d.appendActivity("start", "Scanning "+strings.Join(inputs, ", "))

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
		Level:      strings.ToLower(d.level.Selected),
	}
	st := d.opts.Store
	go func() {
		runner := pipeline.New(opts, func(event pipeline.Event) {
			fyne.Do(func() {
				d.progress.SetValue(event.Progress)
				d.progressLabel.SetText(fmt.Sprintf("%.0f%% · %s", event.Progress*100, event.Stage))
				d.appendActivity(event.Stage, event.Message)
			})
		}, st)
		result, err := runner.Run(context.Background())
		fyne.Do(func() {
			d.scanning = false
			d.runButton.Enable()
			d.progress.SetValue(1)
			if err != nil {
				d.progressLabel.SetText("failed")
				d.appendActivity("error", err.Error())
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
		empty := widget.NewLabel("No coordinates derived. Try a VLM, OCR with a readable phone number, or a GPS-tagged file.")
		empty.Wrapping = fyne.TextWrapWord
		d.candidatesBox.Add(empty)
	}
	for i, candidate := range result.Candidates {
		candidate := candidate
		badge := widget.NewLabel(fmt.Sprintf("%.0f%%", candidate.Confidence*100))
		badge.Importance = confidenceImportance(candidate.Confidence)
		badge.TextStyle = fyne.TextStyle{Bold: true}
		coords := widget.NewLabel(fmt.Sprintf("%.5f, %.5f", candidate.Lat, candidate.Lng))
		coords.TextStyle = fyne.TextStyle{Monospace: true}
		metaRow := container.NewHBox(badge, coords)
		if candidate.RadiusMeters > 0 {
			radius := widget.NewLabel(solvers.FormatRadius(candidate.RadiusMeters))
			radius.Importance = widget.LowImportance
			metaRow.Add(radius)
		}
		source := widget.NewLabel("via " + candidate.Source)
		source.Importance = widget.LowImportance

		reasoning := widget.NewLabel(candidate.Reasoning)
		reasoning.Wrapping = fyne.TextWrapWord

		links := container.NewHBox(
			widget.NewButtonWithIcon("Maps", theme.NavigateNextIcon(), func() {
				openURL(report.MapsURL(candidate.Lat, candidate.Lng))
			}),
			widget.NewButtonWithIcon("Street View", theme.ZoomFitIcon(), func() {
				openURL(report.StreetViewURL(candidate.Lat, candidate.Lng))
			}),
			widget.NewButtonWithIcon("OSM", theme.SearchIcon(), func() {
				openURL(report.OSMURL(candidate.Lat, candidate.Lng))
			}),
			widget.NewButtonWithIcon("Copy", theme.ContentCopyIcon(), func() {
				d.app.Clipboard().SetContent(fmt.Sprintf("%.6f, %.6f", candidate.Lat, candidate.Lng))
			}),
		)
		d.candidatesBox.Add(widget.NewCard(
			fmt.Sprintf("%d. %s", i+1, candidate.Name),
			"",
			container.NewVBox(
				container.NewHBox(newConfidenceMeter(candidate.Confidence), source),
				metaRow,
				reasoning,
				links,
			)))
	}
	d.candidatesBox.Refresh()
	d.candidates = nil
	for _, candidate := range result.Candidates {
		d.candidates = append(d.candidates, report.Candidate{
			Name: candidate.Name, Country: candidate.Country, Region: candidate.Region,
			Source: candidate.Source, Lat: candidate.Lat, Lng: candidate.Lng,
			Confidence: candidate.Confidence, RadiusMeters: candidate.RadiusMeters,
			Reasoning: candidate.Reasoning,
		})
	}
	if d.mapView != nil {
		pins := make([]mapPin, 0, len(result.Candidates))
		for i, candidate := range result.Candidates {
			pins = append(pins, mapPin{Lat: candidate.Lat, Lng: candidate.Lng, Rank: i + 1, Confidence: candidate.Confidence, Name: candidate.Name})
		}
		d.mapView.SetPins(pins)
	}
	d.fillDetails(result)
}

func (d *desktop) fillDetails(result *pipeline.Result) {
	d.detailsBox.RemoveAll()
	first := true
	heading := func(text string) {
		label := widget.NewLabelWithStyle(text, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		label.Importance = widget.HighImportance
		if first {
			d.detailsBox.Add(label)
			first = false
			return
		}
		d.detailsBox.Add(container.NewVBox(widget.NewSeparator(), label))
	}
	line := func(label, value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		text := widget.NewLabel(label + ": " + value)
		text.Wrapping = fyne.TextWrapWord
		d.detailsBox.Add(text)
	}

	heading("Metadata")
	line("summary", result.Metadata.Summary())
	line("inputs", strings.Join(result.Inputs, ", "))
	if result.Metadata.GPS != nil {
		line("embedded GPS", fmt.Sprintf("%.5f, %.5f", result.Metadata.GPS.Lat, result.Metadata.GPS.Lng))
	}
	line("camera", strings.TrimSpace(result.Metadata.CameraMake+" "+result.Metadata.CameraModel))
	line("captured", result.Metadata.CaptureUTC)
	line("weather archive", result.Weather)

	heading("Vision analysis")
	line("description", result.Analysis.Description)
	line("country", strings.TrimSpace(result.Analysis.CountryGuess+" "+result.Analysis.CountryCode))
	line("city", result.Analysis.CityGuess)
	line("specific place", result.Analysis.SpecificPlace)
	line("landmarks", strings.Join(result.Analysis.Landmarks, ", "))
	line("clues", strings.Join(result.Analysis.Clues, " · "))
	line("driving side", result.Analysis.DrivingSide)
	line("shadows", result.Analysis.ShadowDirection)

	if strings.TrimSpace(result.OCRText) != "" {
		heading("OCR text")
		ocr := widget.NewLabel(truncate(result.OCRText, 4000))
		ocr.TextStyle = fyne.TextStyle{Monospace: true}
		ocr.Wrapping = fyne.TextWrapWord
		d.detailsBox.Add(ocr)
	}

	if len(result.Notes) > 0 {
		heading("Notes")
		for _, note := range result.Notes {
			text := widget.NewLabel("• " + note)
			text.Wrapping = fyne.TextWrapWord
			d.detailsBox.Add(text)
		}
	}
	d.detailsBox.Refresh()
}

// confidenceMeter is a thin bar showing a candidate's confidence.
type confidenceMeter struct {
	widget.BaseWidget
	value float64
}

func newConfidenceMeter(value float64) *confidenceMeter {
	meter := &confidenceMeter{value: value}
	meter.ExtendBaseWidget(meter)
	return meter
}

func (m *confidenceMeter) MinSize() fyne.Size { return fyne.NewSize(120, 8) }

func (m *confidenceMeter) CreateRenderer() fyne.WidgetRenderer {
	bg := canvas.NewRectangle(theme.Color(theme.ColorNameSeparator))
	bg.CornerRadius = 4
	fill := canvas.NewRectangle(confidenceColor(m.value))
	fill.CornerRadius = 4
	renderer := &meterRenderer{meter: m, bg: bg, fill: fill}
	renderer.Layout(m.Size())
	return renderer
}

type meterRenderer struct {
	meter    *confidenceMeter
	bg, fill *canvas.Rectangle
}

func (r *meterRenderer) Layout(size fyne.Size) {
	r.bg.Resize(size)
	r.fill.Resize(fyne.NewSize(size.Width*float32(r.meter.value), size.Height))
}

func (r *meterRenderer) MinSize() fyne.Size { return fyne.NewSize(120, 8) }

func (r *meterRenderer) Refresh() {
	r.fill.FillColor = confidenceColor(r.meter.value)
	r.fill.Refresh()
	r.Layout(r.meter.Size())
}

func (r *meterRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.bg, r.fill}
}

func (r *meterRenderer) Destroy() {}

func confidenceColor(confidence float64) color.Color {
	switch {
	case confidence >= 0.7:
		return hexColor("#2e7d5b")
	case confidence >= 0.5:
		return hexColor("#9a6700")
	default:
		return hexColor("#7a7568")
	}
}

func confidenceImportance(confidence float64) widget.Importance {
	switch {
	case confidence >= 0.7:
		return widget.SuccessImportance
	case confidence >= 0.5:
		return widget.WarningImportance
	default:
		return widget.LowImportance
	}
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
		button := widget.NewButtonWithIcon(label, theme.DocumentIcon(), func() {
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

func (d *desktop) appendActivity(stage, message string) {
	d.activityEntries = append(d.activityEntries, activityEntry{stage: stage, message: message})
	if len(d.activityEntries) > 400 {
		d.activityEntries = d.activityEntries[len(d.activityEntries)-400:]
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
