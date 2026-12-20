package cmd

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/table"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/wiyw/geohunt/internal/picker"
	"github.com/wiyw/geohunt/internal/pipeline"
	"github.com/wiyw/geohunt/internal/report"
	"github.com/wiyw/geohunt/internal/store"
	"github.com/wiyw/geohunt/internal/sysprobe"
)

type scanEventMsg pipeline.Event
type scanClosedMsg struct{}
type historyMsg []store.ScanRecord
type pickedMsg struct {
	paths []string
	err   error
}

var (
	tuiAccent = lipgloss.AdaptiveColor{Light: "#0969da", Dark: "#58a6ff"}
	tuiText   = lipgloss.AdaptiveColor{Light: "#1f2328", Dark: "#e6edf3"}
	tuiMuted  = lipgloss.AdaptiveColor{Light: "#59636e", Dark: "#8b949e"}
	tuiBorder = lipgloss.AdaptiveColor{Light: "#d1d9e0", Dark: "#30363d"}
	tuiFocus  = lipgloss.AdaptiveColor{Light: "#0969da", Dark: "#58a6ff"}
	tuiGreen  = lipgloss.AdaptiveColor{Light: "#1a7f37", Dark: "#3fb950"}
	tuiAmber  = lipgloss.AdaptiveColor{Light: "#9a6700", Dark: "#d29922"}
	tuiPurple = lipgloss.AdaptiveColor{Light: "#8250df", Dark: "#d2a8ff"}
	tuiPink   = lipgloss.AdaptiveColor{Light: "#bf3989", Dark: "#ff9bce"}
	tuiCyan   = lipgloss.AdaptiveColor{Light: "#1b7c83", Dark: "#39c5cf"}
	tuiChipBg = lipgloss.AdaptiveColor{Light: "#eaeef2", Dark: "#21262d"}
)

type tuiModel struct {
	input      textinput.Model
	focus      int
	toggles    []string
	toggleOn   []bool
	toggleIdx  int
	log        viewport.Model
	cand       table.Model
	hist       table.Model
	showHist   bool
	events     chan pipeline.Event
	scanning   bool
	spin       spinner.Model
	status     string
	logLines   []string
	reportPath string
	candidates []report.Candidate
	width      int
	height     int
	profile    sysprobe.Profile
	st         *store.Store
}

func newTUIModel(profile sysprobe.Profile, st *store.Store) tuiModel {
	input := textinput.New()
	input.Placeholder = "image/video path or https:// social media URL"
	input.CharLimit = 2048
	input.Width = 72
	input.Prompt = "❯ "
	input.Focus()

	logPane := viewport.New(80, 8)
	ready := subtleStyle.Render("Ready. Type a path, press f to pick files, or p for Apple Photos.")
	logPane.SetContent(ready)

	return tuiModel{
		input:    input,
		toggles:  []string{"Offline", "OCR", "Weather"},
		toggleOn: []bool{false, true, true},
		log:      logPane,
		cand:     newCandidateTable(),
		hist:     newHistoryTable(),
		spin:     spinner.New(spinner.WithSpinner(spinner.Dot)),
		status:   fmt.Sprintf("tier %d · %d GB RAM · default model %s", profile.Tier, profile.RAMGB, profile.DefaultModel),
		logLines: []string{ready},
		profile:  profile,
		st:       st,
	}
}

func newCandidateTable() table.Model {
	columns := []table.Column{
		{Title: "#", Width: 3},
		{Title: "Conf", Width: 6},
		{Title: "Candidate", Width: 40},
		{Title: "Coordinates", Width: 21},
		{Title: "Source", Width: 10},
	}
	t := table.New(table.WithColumns(columns), table.WithFocused(false), table.WithHeight(8))
	styles := table.DefaultStyles()
	styles.Header = styles.Header.
		BorderStyle(lipgloss.NormalBorder()).
		BorderForeground(tuiBorder).
		BorderBottom(true).
		Bold(true)
	styles.Selected = styles.Selected.
		Foreground(lipgloss.Color("#ffffff")).
		Background(lipgloss.Color("#6639ba"))
	t.SetStyles(styles)
	return t
}

func newHistoryTable() table.Model {
	columns := []table.Column{
		{Title: "When", Width: 12},
		{Title: "Input", Width: 30},
		{Title: "Tier", Width: 5},
		{Title: "Top candidate", Width: 34},
	}
	t := table.New(table.WithColumns(columns), table.WithFocused(false), table.WithHeight(8))
	styles := table.DefaultStyles()
	styles.Header = styles.Header.Bold(true)
	t.SetStyles(styles)
	return t
}

func (m tuiModel) Init() tea.Cmd {
	return tea.Batch(textinput.Blink, m.spin.Tick)
}

func (m tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.resize()
		return m, nil

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		if m.scanning {
			return m, cmd
		}
		return m, nil

	case scanEventMsg:
		event := pipeline.Event(msg)
		if event.Done {
			m.scanning = false
			if event.Err != nil {
				m.logLines = append(m.logLines, errStyle.Render("error: ")+event.Err.Error())
			}
			if event.Result != nil {
				m.reportPath = event.Result.ReportPath
				m.candidates = nil
				rows := make([]table.Row, 0, len(event.Result.Candidates))
				for i, candidate := range event.Result.Candidates {
					m.candidates = append(m.candidates, report.Candidate{
						Name: candidate.Name, Country: candidate.Country, Region: candidate.Region,
						Source: candidate.Source, Lat: candidate.Lat, Lng: candidate.Lng,
						Confidence: candidate.Confidence, RadiusMeters: candidate.RadiusMeters,
						Reasoning: candidate.Reasoning,
					})
					rows = append(rows, table.Row{
						fmt.Sprintf("%d", i+1),
						fmt.Sprintf("%.0f%%", candidate.Confidence*100),
						truncateName(candidate.Name, 40),
						fmt.Sprintf("%.5f, %.5f", candidate.Lat, candidate.Lng),
						candidate.Source,
					})
				}
				m.cand.SetRows(rows)
				m.appendLog("done", fmt.Sprintf("%d candidate(s) ranked", len(event.Result.Candidates)), 1)
				if event.Result.ReportPath != "" {
					m.logLines = append(m.logLines, subtleStyle.Render("map: "+event.Result.ReportPath))
				}
			}
			m.syncLog()
			return m, nil
		}
		m.appendLog(event.Stage, event.Message, event.Progress)
		m.syncLog()
		return m, listenCmd(m.events)

	case scanClosedMsg:
		m.scanning = false
		return m, nil

	case pickedMsg:
		if msg.err != nil {
			if !errors.Is(msg.err, picker.ErrCancelled) {
				m.status = "picker: " + msg.err.Error()
			}
			return m, nil
		}
		if len(msg.paths) == 0 {
			return m, nil
		}
		current := strings.TrimSpace(m.input.Value())
		parts := make([]string, 0, len(msg.paths)+1)
		if current != "" {
			parts = append(parts, current)
		}
		for _, path := range msg.paths {
			parts = append(parts, quoteArg(path))
		}
		m.input.SetValue(strings.Join(parts, " "))
		m.input.CursorEnd()
		m.status = fmt.Sprintf("added %d file(s) · press enter to scan", len(msg.paths))
		return m, nil

	case historyMsg:
		rows := make([]table.Row, 0, len(msg))
		for _, rec := range msg {
			rows = append(rows, table.Row{
				rec.StartedAt.Format("01-02 15:04"),
				truncateName(rec.Input, 30),
				fmt.Sprintf("%d", rec.Tier),
				truncateName(rec.TopCandidate, 34),
			})
		}
		m.hist.SetRows(rows)
		m.showHist = true
		return m, nil

	case tea.MouseMsg:
		return m.handleMouse(msg)

	case tea.KeyMsg:
		return m.handleKey(msg)
	}

	var cmd tea.Cmd
	switch m.focus {
	case 0:
		m.input, cmd = m.input.Update(msg)
	case 2:
		m.log, cmd = m.log.Update(msg)
	case 3:
		if m.showHist {
			m.hist, cmd = m.hist.Update(msg)
		} else {
			m.cand, cmd = m.cand.Update(msg)
		}
	}
	return m, cmd
}

func (m *tuiModel) resize() {
	if m.width == 0 || m.height == 0 {
		return
	}
	width := m.contentWidth()
	m.input.Width = max(16, width-8)

	available := m.height - 15
	if available < 8 {
		available = 8
	}
	logHeight := available / 3
	if logHeight < 3 {
		logHeight = 3
	}
	tableHeight := available - logHeight
	if tableHeight < 3 {
		tableHeight = 3
	}
	m.log.Width = max(20, width-6)
	m.log.Height = logHeight
	m.cand.SetWidth(max(30, width-4))
	m.cand.SetHeight(tableHeight)
	m.hist.SetWidth(max(30, width-4))
	m.hist.SetHeight(tableHeight)

	nameWidth := width - 4 - (3 + 6 + 21 + 10) - 12
	if nameWidth < 12 {
		nameWidth = 12
	}
	if nameWidth > 52 {
		nameWidth = 52
	}
	m.cand.SetColumns([]table.Column{
		{Title: "#", Width: 3},
		{Title: "Conf", Width: 6},
		{Title: "Candidate", Width: nameWidth},
		{Title: "Coordinates", Width: 21},
		{Title: "Source", Width: 10},
	})
}

func (m tuiModel) contentWidth() int {
	if m.width == 0 {
		return 80
	}
	return max(24, m.width-2)
}

func (m tuiModel) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if key == "ctrl+c" {
		return m, tea.Quit
	}
	if m.focus != 0 {
		switch key {
		case "q":
			return m, tea.Quit
		case "o":
			return m, m.perform(actionMap)
		case "g":
			return m, m.perform(actionStreet)
		case "h":
			return m, m.perform(actionHistory)
		case "f":
			return m, m.perform(actionPickFiles)
		case "p":
			return m, m.perform(actionPickPhotos)
		case "m":
			return m, m.perform(actionMaps)
		}
	}

	switch key {
	case "tab":
		m.setFocus((m.focus + 1) % 4)
		return m, nil
	case "shift+tab":
		m.setFocus((m.focus + 3) % 4)
		return m, nil
	case "enter":
		switch m.focus {
		case 0:
			return m, m.perform(actionScan)
		case 1:
			m.toggleOn[m.toggleIdx] = !m.toggleOn[m.toggleIdx]
			return m, nil
		case 3:
			return m, m.perform(actionMap)
		}
	case " ":
		if m.focus == 1 {
			m.toggleOn[m.toggleIdx] = !m.toggleOn[m.toggleIdx]
			return m, nil
		}
	case "up", "k", "left":
		if m.focus == 1 {
			if m.toggleIdx > 0 {
				m.toggleIdx--
			}
			return m, nil
		}
	case "down", "j", "right":
		if m.focus == 1 {
			if m.toggleIdx < len(m.toggles)-1 {
				m.toggleIdx++
			}
			return m, nil
		}
	case "esc":
		m.setFocus(0)
		return m, nil
	}

	var cmd tea.Cmd
	switch m.focus {
	case 0:
		m.input, cmd = m.input.Update(msg)
	case 2:
		m.log, cmd = m.log.Update(msg)
	case 3:
		if m.showHist {
			m.hist, cmd = m.hist.Update(msg)
		} else {
			m.cand, cmd = m.cand.Update(msg)
		}
	}
	return m, cmd
}

func (m tuiModel) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if msg.Action != tea.MouseActionPress || msg.Button != tea.MouseButtonLeft {
		return m, nil
	}
	for _, button := range m.layoutButtons() {
		if msg.Y == buttonRowY && msg.X >= button.X0 && msg.X < button.X1 {
			return m, m.perform(button.Def.Action)
		}
	}
	for _, chip := range m.layoutToggles() {
		if msg.Y == toggleRowY && msg.X >= chip.X0 && msg.X < chip.X1 {
			m.focus = 1
			m.toggleIdx = chip.Index
			m.toggleOn[chip.Index] = !m.toggleOn[chip.Index]
			return m, nil
		}
	}
	return m, nil
}

func (m *tuiModel) setFocus(focus int) {
	m.focus = focus
	if focus == 0 {
		m.input.Focus()
	} else {
		m.input.Blur()
	}
	if focus == 3 {
		m.cand.Focus()
	} else {
		m.cand.Blur()
	}
}

type buttonAction int

const (
	actionScan buttonAction = iota
	actionPickFiles
	actionPickPhotos
	actionMap
	actionMaps
	actionStreet
	actionHistory
)

type buttonDef struct {
	Label   string
	Action  buttonAction
	Enabled bool
}

type laidOutButton struct {
	Def    buttonDef
	X0, X1 int
}

type laidOutToggle struct {
	Index  int
	X0, X1 int
}

const (
	buttonRowY = 3 // header(1) + input box top border(1) + input line(1)
	toggleRowY = 5 // header(1) + input box(4)
)

func (m tuiModel) buttons() []buttonDef {
	return []buttonDef{
		{"Scan ⏎", actionScan, true},
		{"Files f", actionPickFiles, true},
		{"Photos p", actionPickPhotos, runtime.GOOS == "darwin"},
		{"Maps m", actionMaps, len(m.candidates) > 0},
		{"Street g", actionStreet, len(m.candidates) > 0},
		{"Report o", actionMap, m.reportPath != ""},
		{"History h", actionHistory, true},
	}
}

func (m tuiModel) layoutButtons() []laidOutButton {
	var out []laidOutButton
	x := 2 // border + padding
	limit := m.contentWidth() - 2
	for _, def := range m.buttons() {
		width := lipgloss.Width(" " + def.Label + " ")
		if x+width > limit {
			break
		}
		out = append(out, laidOutButton{Def: def, X0: x, X1: x + width})
		x += width + 1
	}
	return out
}

func (m tuiModel) renderButtons() string {
	layout := m.layoutButtons()
	parts := make([]string, 0, len(layout))
	for _, button := range layout {
		label := " " + button.Def.Label + " "
		style := lipgloss.NewStyle().Foreground(tuiAccent).Background(tuiChipBg)
		switch {
		case !button.Def.Enabled:
			style = style.Foreground(tuiMuted)
		case button.Def.Action == actionScan:
			style = style.Bold(true).Foreground(lipgloss.Color("#ffffff")).Background(tuiGreen)
		}
		parts = append(parts, style.Render(label))
	}
	return strings.Join(parts, " ")
}

func (m tuiModel) layoutToggles() []laidOutToggle {
	var out []laidOutToggle
	x := 1
	for i, name := range m.toggles {
		width := lipgloss.Width(toggleLabel(m, i) + " " + name + " ")
		out = append(out, laidOutToggle{Index: i, X0: x, X1: x + width})
		x += width + 1
	}
	return out
}

func toggleLabel(m tuiModel, index int) string {
	if m.toggleOn[index] {
		return " ◉"
	}
	return " ○"
}

func (m tuiModel) renderToggles() string {
	parts := make([]string, 0, len(m.toggles))
	for i, name := range m.toggles {
		label := toggleLabel(m, i) + " " + name + " "
		style := lipgloss.NewStyle().Foreground(tuiMuted)
		if m.toggleOn[i] {
			style = style.Foreground(tuiAccent).Background(tuiChipBg)
		}
		if m.focus == 1 && m.toggleIdx == i {
			style = style.Bold(true).Underline(true)
		}
		parts = append(parts, style.Render(label))
	}
	return " " + strings.Join(parts, " ")
}

func (m *tuiModel) perform(action buttonAction) tea.Cmd {
	switch action {
	case actionScan:
		return m.startScan()
	case actionPickFiles:
		return m.pickMedia("files")
	case actionPickPhotos:
		return m.pickMedia("photos")
	case actionMap:
		return m.openReport()
	case actionMaps:
		return m.openMaps()
	case actionStreet:
		return m.openStreetView()
	case actionHistory:
		m.showHist = !m.showHist
		if m.showHist {
			return m.loadHistory()
		}
	}
	return nil
}

func (m *tuiModel) startScan() tea.Cmd {
	inputs := splitInputs(m.input.Value())
	if len(inputs) == 0 {
		m.status = "enter a file path or URL first"
		return nil
	}
	if m.scanning {
		return nil
	}
	opts := pipeline.Options{
		Inputs:       inputs,
		Offline:      m.toggleOn[0],
		UseOCR:       m.toggleOn[1],
		UseWeather:   m.toggleOn[2] && !m.toggleOn[0],
		UseTachyon:   true,
		MaxFrames:    flagMaxFrames,
		Model:        flagModel,
		OllamaHost:   flagOllamaHost,
		Profile:      m.profile,
		PredictorCmd: flagPredictorCmd,
		Level:        flagLevel,
	}
	if opts.MaxFrames <= 0 {
		opts.MaxFrames = m.profile.MaxFrames
	}
	if opts.Model == "" {
		opts.Model = m.profile.DefaultModel
	}
	events := make(chan pipeline.Event, 64)
	m.events = events
	m.scanning = true
	m.appendLog("start", "scanning "+strings.Join(inputs, ", "), 0)
	m.syncLog()
	st := m.st
	go func() {
		runner := pipeline.New(opts, func(event pipeline.Event) { events <- event }, st)
		result, err := runner.Run(context.Background())
		events <- pipeline.Event{Done: true, Result: result, Err: err}
		close(events)
	}()
	return tea.Batch(listenCmd(events), m.spin.Tick)
}

func listenCmd(events <-chan pipeline.Event) tea.Cmd {
	return func() tea.Msg {
		event, ok := <-events
		if !ok {
			return scanClosedMsg{}
		}
		return scanEventMsg(event)
	}
}

func (m *tuiModel) pickMedia(source string) tea.Cmd {
	return func() tea.Msg {
		paths, err := picker.PickFiles(context.Background(), source)
		return pickedMsg{paths: paths, err: err}
	}
}

func (m *tuiModel) openReport() tea.Cmd {
	path := m.reportPath
	if path == "" {
		m.status = "no map yet: run a scan first"
		return nil
	}
	return func() tea.Msg {
		_ = report.OpenBrowser(path)
		return nil
	}
}

func (m *tuiModel) openMaps() tea.Cmd {
	if len(m.candidates) == 0 {
		m.status = "no candidate yet: run a scan first"
		return nil
	}
	top := m.candidates[0]
	target := report.MapsURL(top.Lat, top.Lng)
	return func() tea.Msg {
		_ = report.OpenBrowser(target)
		return nil
	}
}

func (m *tuiModel) openStreetView() tea.Cmd {
	if len(m.candidates) == 0 {
		m.status = "no candidate yet: run a scan first"
		return nil
	}
	top := m.candidates[0]
	target := report.StreetViewURL(top.Lat, top.Lng)
	return func() tea.Msg {
		_ = report.OpenBrowser(target)
		return nil
	}
}

func (m *tuiModel) loadHistory() tea.Cmd {
	st := m.st
	if st == nil {
		m.status = "history database unavailable"
		return nil
	}
	return func() tea.Msg {
		records, err := st.RecentScans(50)
		if err != nil {
			return historyMsg(nil)
		}
		return historyMsg(records)
	}
}

func (m *tuiModel) syncLog() {
	if len(m.logLines) > 500 {
		m.logLines = m.logLines[len(m.logLines)-500:]
	}
	m.log.SetContent(strings.Join(m.logLines, "\n"))
	m.log.GotoBottom()
}

func (m *tuiModel) appendLog(stage, message string, progress float64) {
	message = truncateName(message, max(20, m.contentWidth()-18))
	badge := lipgloss.NewStyle().
		Foreground(stageColor(stage)).
		Render(fmt.Sprintf("%-8s", stage))
	bar := ""
	if progress > 0 && progress < 1 {
		bar = " " + miniBar(progress, 6)
	}
	m.logLines = append(m.logLines, fmt.Sprintf("%s%s %s", badge, bar, message))
}

func miniBar(progress float64, width int) string {
	filled := int(progress*float64(width) + 0.5)
	if filled < 0 {
		filled = 0
	}
	if filled > width {
		filled = width
	}
	return accentStyle.Render(strings.Repeat("━", filled)) +
		subtleStyle.Render(strings.Repeat("─", width-filled))
}

func stageColor(stage string) lipgloss.TerminalColor {
	switch stage {
	case "probe":
		return tuiAccent
	case "ingest":
		return tuiCyan
	case "metadata":
		return tuiPurple
	case "frames":
		return tuiPink
	case "ocr":
		return tuiAmber
	case "vlm", "ml", "judge":
		return tuiGreen
	case "solve":
		return tuiAccent
	case "report":
		return tuiCyan
	case "done", "start":
		return tuiGreen
	default:
		return tuiMuted
	}
}

func (m tuiModel) renderHeader() string {
	logo := lipgloss.NewStyle().
		Bold(true).
		Foreground(lipgloss.Color("#ffffff")).
		Background(tuiAccent).
		Padding(0, 1).
		Render("geohunt")
	tagline := subtleStyle.Render("OSINT geolocation · zero API keys")
	badge := lipgloss.NewStyle().
		Foreground(tuiMuted).
		Background(tuiChipBg).
		Padding(0, 1).
		Render(fmt.Sprintf("tier %d · %s", m.profile.Tier, m.profile.DefaultModel))
	width := m.contentWidth()
	line := lipgloss.JoinHorizontal(lipgloss.Center, logo, " ", tagline, "  ", badge)
	if lipgloss.Width(line) > width {
		line = lipgloss.JoinHorizontal(lipgloss.Center, logo, "  ", badge)
	}
	if lipgloss.Width(line) > width {
		line = logo
	}
	return line
}

func (m tuiModel) footerLine() string {
	variants := []string{
		"enter scan · tab pane · f files · p photos · m maps · o report · g street · h history · q quit",
		"enter scan · tab pane · f pick · m maps · o report · g street · h history · q quit",
		"enter scan · tab pane · q quit",
	}
	width := m.contentWidth()
	for _, variant := range variants {
		if lipgloss.Width(variant) <= width {
			return subtleStyle.Render(variant)
		}
	}
	return subtleStyle.Render(truncateName(variants[len(variants)-1], width))
}

func boxStyle(focused bool) lipgloss.Style {
	border := tuiBorder
	if focused {
		border = tuiFocus
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(border).
		Padding(0, 1)
}

func sectionTitle(text string, focused bool) string {
	style := lipgloss.NewStyle().Bold(true).Foreground(tuiMuted)
	if focused {
		style = style.Foreground(tuiAccent)
	}
	return style.Render(text)
}

func (m tuiModel) candidateDetail() string {
	if len(m.candidates) == 0 {
		return subtleStyle.Render("no candidates yet")
	}
	index := m.cand.Cursor()
	if index < 0 || index >= len(m.candidates) {
		index = 0
	}
	candidate := m.candidates[index]
	detail := fmt.Sprintf("%.0f%%  %s", candidate.Confidence*100, candidate.Name)
	if radius := candidate.Radius(); radius != "" {
		detail += " · " + radius
	}
	if candidate.Reasoning != "" {
		detail += " · " + candidate.Reasoning
	}
	return lipgloss.NewStyle().Foreground(tuiText).
		Render(truncateName(detail, max(20, m.contentWidth()-8)))
}

func (m tuiModel) statusLine() string {
	if m.scanning {
		return m.spin.View() + " " + accentStyle.Render("scanning…")
	}
	if m.status == "" {
		return subtleStyle.Render("ready")
	}
	return m.status
}

func (m tuiModel) View() string {
	if m.width == 0 {
		return "geohunt starting…"
	}
	width := m.contentWidth()

	inputBox := boxStyle(m.focus == 0).
		Width(width - 2).
		Render(m.input.View() + "\n" + m.renderButtons())

	logBox := boxStyle(m.focus == 2).
		Width(width - 2).
		Render(sectionTitle("ACTIVITY", m.focus == 2) + "\n" + m.log.View())

	var bottomInner string
	if m.showHist {
		bottomInner = sectionTitle("HISTORY", m.focus == 3) + "\n" + m.hist.View()
	} else {
		bottomInner = sectionTitle("CANDIDATES", m.focus == 3) + "\n" + m.cand.View() + "\n" + m.candidateDetail()
	}
	bottomBox := boxStyle(m.focus == 3).Width(width - 2).Render(bottomInner)

	footer := m.footerLine()

	return lipgloss.JoinVertical(lipgloss.Left,
		m.renderHeader(),
		inputBox,
		m.renderToggles(),
		logBox,
		bottomBox,
		m.statusLine(),
		footer,
	)
}

// splitInputs splits the input bar into paths and URLs, honoring double
// quotes (and backslash escapes inside them) so picked paths with spaces work.
func splitInputs(s string) []string {
	var out []string
	var b strings.Builder
	inQuote := false
	escaped := false
	hasToken := false
	for _, r := range s {
		switch {
		case escaped:
			if r != '"' && r != '\\' {
				b.WriteRune('\\')
			}
			b.WriteRune(r)
			escaped = false
		case inQuote && r == '\\':
			escaped = true
		case r == '"':
			inQuote = !inQuote
			hasToken = true
		case (r == ' ' || r == '\t' || r == '\n') && !inQuote:
			if hasToken {
				out = append(out, b.String())
				b.Reset()
				hasToken = false
			}
		default:
			b.WriteRune(r)
			hasToken = true
		}
	}
	if hasToken {
		out = append(out, b.String())
	}
	return out
}

// quoteArg quotes a path for the input bar when it contains spaces or quotes.
func quoteArg(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"\\") {
		return s
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func truncateName(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n || n <= 1 {
		return s
	}
	return string(runes[:n-1]) + "…"
}

func runTUI() error {
	profile := sysprobe.Probe()
	var st *store.Store
	if opened, err := store.Open(""); err == nil {
		st = opened
		defer st.Close()
	}
	model := newTUIModel(profile, st)
	program := tea.NewProgram(model, tea.WithAltScreen(), tea.WithMouseCellMotion())
	_, err := program.Run()
	return err
}
