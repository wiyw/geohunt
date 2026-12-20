//go:build gui

package nativeui

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/png"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/widget"
)

// mapPin is one candidate shown on the built-in map.
type mapPin struct {
	Lat        float64
	Lng        float64
	Rank       int
	Confidence float64
	Name       string
}

// tileMap is a small slippy map widget: it composites OpenStreetMap raster
// tiles (cached on disk) and draws the scan's candidate pins on top. It is
// intentionally read-only - pan/zoom is done with the buttons - so the app
// stays usable without a browser or a web view.
type tileMap struct {
	widget.BaseWidget

	mu          sync.Mutex
	centerLat   float64
	centerLng   float64
	zoom        int
	pins        []mapPin
	tiles       map[string]image.Image
	loading     map[string]bool
	failed      map[string]bool
	cacheDir    string
	client      *http.Client
	network     bool
	lastSize    fyne.Size
	onPinTapped func(index int)

	image *canvas.Image
}

func newTileMap() *tileMap {
	cacheDir := ""
	if dir, err := os.UserCacheDir(); err == nil {
		cacheDir = filepath.Join(dir, "geohunt", "tiles")
	}
	m := &tileMap{
		centerLat: 20,
		centerLng: 0,
		zoom:      2,
		tiles:     map[string]image.Image{},
		loading:   map[string]bool{},
		failed:    map[string]bool{},
		cacheDir:  cacheDir,
		client:    &http.Client{Timeout: 10 * time.Second},
		network:   true,
	}
	m.ExtendBaseWidget(m)
	return m
}

// CenterOn moves the view to a coordinate at the current zoom.
func (m *tileMap) CenterOn(lat, lng float64) {
	m.mu.Lock()
	m.centerLat, m.centerLng = clampView(lat, lng)
	m.mu.Unlock()
	m.Refresh()
}

// SetOnPinTapped is called with the pin index when it is clicked.
func (m *tileMap) SetOnPinTapped(callback func(index int)) {
	m.mu.Lock()
	m.onPinTapped = callback
	m.mu.Unlock()
}

// Dragged pans the map with the mouse.
func (m *tileMap) Dragged(event *fyne.DragEvent) {
	m.mu.Lock()
	centerX, centerY := project(m.centerLat, m.centerLng, m.zoom)
	centerX -= float64(event.Dragged.DX)
	centerY -= float64(event.Dragged.DY)
	m.centerLat, m.centerLng = clampView(unproject(centerX, centerY, m.zoom))
	m.mu.Unlock()
	m.Refresh()
}

// DragEnd satisfies fyne.Draggable.
func (m *tileMap) DragEnd() {}

// Scrolled zooms around the pointer.
func (m *tileMap) Scrolled(event *fyne.ScrollEvent) {
	m.mu.Lock()
	oldZoom := m.zoom
	newZoom := oldZoom
	if event.Scrolled.DY > 0 && newZoom < 18 {
		newZoom++
	} else if event.Scrolled.DY < 0 && newZoom > 1 {
		newZoom--
	}
	if newZoom == oldZoom {
		m.mu.Unlock()
		return
	}
	size := m.lastSize
	centerX, centerY := project(m.centerLat, m.centerLng, oldZoom)
	originX := centerX - float64(size.Width)/2
	originY := centerY - float64(size.Height)/2
	underLat, underLng := unproject(
		originX+float64(event.Position.X),
		originY+float64(event.Position.Y), oldZoom)
	pinX, pinY := project(underLat, underLng, newZoom)
	centerX = pinX + (float64(size.Width)/2 - float64(event.Position.X))
	centerY = pinY + (float64(size.Height)/2 - float64(event.Position.Y))
	m.centerLat, m.centerLng = clampView(unproject(centerX, centerY, newZoom))
	m.zoom = newZoom
	m.mu.Unlock()
	m.Refresh()
}

// Tapped selects the pin under the pointer.
func (m *tileMap) Tapped(event *fyne.PointEvent) {
	m.mu.Lock()
	zoom := m.zoom
	size := m.lastSize
	pins := append([]mapPin{}, m.pins...)
	callback := m.onPinTapped
	centerX, centerY := project(m.centerLat, m.centerLng, zoom)
	m.mu.Unlock()
	originX := centerX - float64(size.Width)/2
	originY := centerY - float64(size.Height)/2
	best := -1
	bestDistance := 16.0
	for i, pin := range pins {
		pinX, pinY := project(pin.Lat, pin.Lng, zoom)
		distance := math.Hypot(
			pinX-originX-float64(event.Position.X),
			pinY-originY-float64(event.Position.Y))
		if distance < bestDistance {
			bestDistance = distance
			best = i
		}
	}
	if best >= 0 && callback != nil {
		callback(best)
	}
}

func clampView(lat, lon float64) (float64, float64) {
	if lat > 85 {
		lat = 85
	}
	if lat < -85 {
		lat = -85
	}
	for lon < -180 {
		lon += 360
	}
	for lon > 180 {
		lon -= 360
	}
	return lat, lon
}

func (m *tileMap) SetPins(pins []mapPin) {
	m.mu.Lock()
	m.pins = pins
	if len(pins) > 0 {
		m.centerLat, m.centerLng = pins[0].Lat, pins[0].Lng
		m.zoom = 13
	}
	m.mu.Unlock()
	m.FitPins()
}

// FitPins centres the view on the pins and picks a zoom that keeps them all
// visible (never closer than street level for a single pin).
func (m *tileMap) FitPins() {
	m.mu.Lock()
	pins := append([]mapPin{}, m.pins...)
	size := m.lastSize
	m.mu.Unlock()
	if len(pins) == 0 {
		m.Refresh()
		return
	}
	minLat, maxLat := pins[0].Lat, pins[0].Lat
	minLng, maxLng := pins[0].Lng, pins[0].Lng
	for _, pin := range pins[1:] {
		minLat = math.Min(minLat, pin.Lat)
		maxLat = math.Max(maxLat, pin.Lat)
		minLng = math.Min(minLng, pin.Lng)
		maxLng = math.Max(maxLng, pin.Lng)
	}
	width := float64(size.Width)
	height := float64(size.Height)
	if width < 100 {
		width = 600
	}
	if height < 100 {
		height = 400
	}
	zoom := 15
	for zoom > 1 {
		x0, y0 := project(maxLat, minLng, zoom)
		x1, y1 := project(minLat, maxLng, zoom)
		if math.Abs(x1-x0) < width*0.75 && math.Abs(y1-y0) < height*0.75 {
			break
		}
		zoom--
	}
	if len(pins) == 1 {
		zoom = 13
	}
	m.mu.Lock()
	m.centerLat = (minLat + maxLat) / 2
	m.centerLng = (minLng + maxLng) / 2
	m.zoom = zoom
	m.mu.Unlock()
	m.Refresh()
}

func (m *tileMap) ZoomIn() {
	m.mu.Lock()
	if m.zoom < 18 {
		m.zoom++
	}
	m.mu.Unlock()
	m.Refresh()
}

func (m *tileMap) ZoomOut() {
	m.mu.Lock()
	if m.zoom > 1 {
		m.zoom--
	}
	m.mu.Unlock()
	m.Refresh()
}

func (m *tileMap) CreateRenderer() fyne.WidgetRenderer {
	m.image = canvas.NewImageFromImage(image.NewRGBA(image.Rect(0, 0, 1, 1)))
	m.image.FillMode = canvas.ImageFillStretch
	m.image.ScaleMode = canvas.ImageScaleSmooth
	return &tileMapRenderer{owner: m, image: m.image}
}

type tileMapRenderer struct {
	owner *tileMap
	image *canvas.Image
}

func (r *tileMapRenderer) Layout(size fyne.Size) {
	r.image.Resize(size)
	r.owner.mu.Lock()
	r.owner.lastSize = size
	r.owner.mu.Unlock()
	r.image.Image = r.owner.render(size)
}

func (r *tileMapRenderer) MinSize() fyne.Size { return fyne.NewSize(480, 320) }

func (r *tileMapRenderer) Refresh() {
	r.image.Image = r.owner.render(r.owner.Size())
	r.image.Refresh()
}

func (r *tileMapRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.image}
}

func (r *tileMapRenderer) Destroy() {}

func project(lat, lng float64, zoom int) (x, y float64) {
	if lat > 85.0511 {
		lat = 85.0511
	}
	if lat < -85.0511 {
		lat = -85.0511
	}
	world := 256.0 * math.Pow(2, float64(zoom))
	x = (lng + 180) / 360 * world
	latRad := lat * math.Pi / 180
	y = (1 - math.Log(math.Tan(latRad)+1/math.Cos(latRad))/math.Pi) / 2 * world
	return
}

func unproject(x, y float64, zoom int) (lat, lng float64) {
	world := 256.0 * math.Pow(2, float64(zoom))
	lng = x/world*360 - 180
	n := math.Pi - 2*math.Pi*y/world
	lat = 180 / math.Pi * math.Atan(math.Sinh(n))
	return
}

func (m *tileMap) render(size fyne.Size) image.Image {
	width := int(size.Width)
	height := int(size.Height)
	if width < 1 {
		width = 1
	}
	if height < 1 {
		height = 1
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: color.NRGBA{R: 221, G: 226, B: 216, A: 255}}, image.Point{}, draw.Src)

	m.mu.Lock()
	zoom := m.zoom
	centerX, centerY := project(m.centerLat, m.centerLng, zoom)
	pins := append([]mapPin{}, m.pins...)
	tiles := make(map[string]image.Image, len(m.tiles))
	for key, tile := range m.tiles {
		tiles[key] = tile
	}
	m.mu.Unlock()

	originX := centerX - float64(width)/2
	originY := centerY - float64(height)/2
	count := int(math.Pow(2, float64(zoom)))
	firstTileX := int(math.Floor(originX / 256))
	lastTileX := int(math.Floor((originX + float64(width)) / 256))
	firstTileY := int(math.Floor(originY / 256))
	lastTileY := int(math.Floor((originY + float64(height)) / 256))

	for tileY := firstTileY; tileY <= lastTileY; tileY++ {
		if tileY < 0 || tileY >= count {
			continue
		}
		for tileX := firstTileX; tileX <= lastTileX; tileX++ {
			wrapped := ((tileX % count) + count) % count
			key := fmt.Sprintf("%d/%d/%d", zoom, wrapped, tileY)
			tile, ok := tiles[key]
			if !ok {
				m.requestTile(zoom, wrapped, tileY)
				continue
			}
			dx := int(float64(tileX*256) - originX)
			dy := int(float64(tileY*256) - originY)
			draw.Draw(img, image.Rect(dx, dy, dx+256, dy+256), tile, image.Point{}, draw.Over)
		}
	}

	for _, pin := range pins {
		px, py := project(pin.Lat, pin.Lng, zoom)
		drawPin(img, int(px-originX), int(py-originY), pin)
	}
	return img
}

func drawPin(img *image.RGBA, cx, cy int, pin mapPin) {
	radius := 5.0
	if pin.Rank == 1 {
		radius = 8
	}
	fill := color.NRGBA{R: 107, G: 114, B: 128, A: 255}
	switch {
	case pin.Rank == 1:
		fill = color.NRGBA{R: 14, G: 107, B: 92, A: 255}
	case pin.Confidence >= 0.6:
		fill = color.NRGBA{R: 138, G: 109, B: 31, A: 255}
	}
	for dy := int(-radius - 3); dy <= int(radius+3); dy++ {
		for dx := int(-radius - 3); dx <= int(radius+3); dx++ {
			distance := math.Hypot(float64(dx), float64(dy))
			switch {
			case distance <= radius:
				setPixel(img, cx+dx, cy+dy, fill)
			case distance <= radius+2:
				setPixel(img, cx+dx, cy+dy, color.NRGBA{R: 255, G: 255, B: 255, A: 235})
			}
		}
	}
}

func setPixel(img *image.RGBA, x, y int, c color.Color) {
	if x < img.Rect.Min.X || x >= img.Rect.Max.X || y < img.Rect.Min.Y || y >= img.Rect.Max.Y {
		return
	}
	img.Set(x, y, c)
}

func (m *tileMap) requestTile(zoom, x, y int) {
	key := fmt.Sprintf("%d/%d/%d", zoom, x, y)
	m.mu.Lock()
	if m.loading[key] || m.failed[key] {
		m.mu.Unlock()
		return
	}
	m.loading[key] = true
	cacheDir := m.cacheDir
	client := m.client
	network := m.network
	m.mu.Unlock()

	go func() {
		var data []byte
		cachePath := ""
		if cacheDir != "" {
			cachePath = filepath.Join(cacheDir, fmt.Sprintf("%d_%d_%d.png", zoom, x, y))
			data, _ = os.ReadFile(cachePath)
		}
		if len(data) == 0 && network {
			address := fmt.Sprintf("https://tile.openstreetmap.org/%d/%d/%d.png", zoom, x, y)
			request, err := http.NewRequest(http.MethodGet, address, nil)
			if err == nil {
				request.Header.Set("User-Agent", "geohunt/1.0 (desktop app; https://github.com/wiyw/geohunt)")
				if response, err := client.Do(request); err == nil {
					body, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
					_ = response.Body.Close()
					if response.StatusCode == http.StatusOK {
						data = body
						if cachePath != "" {
							_ = os.MkdirAll(filepath.Dir(cachePath), 0o755)
							_ = os.WriteFile(cachePath, data, 0o644)
						}
					}
				}
			}
		}
		if len(data) > 0 {
			if tile, _, err := image.Decode(bytes.NewReader(data)); err == nil {
				m.mu.Lock()
				m.tiles[key] = tile
				delete(m.loading, key)
				m.mu.Unlock()
				fyne.Do(func() { m.Refresh() })
				return
			}
		}
		m.mu.Lock()
		delete(m.loading, key)
		m.failed[key] = true
		m.mu.Unlock()
	}()
}
