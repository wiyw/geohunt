package solvers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// WeatherDay is one day of the Open-Meteo historical archive.
type WeatherDay struct {
	Date    string  `json:"date"`
	TempMax float64 `json:"temp_max"`
	TempMin float64 `json:"temp_min"`
	Precip  float64 `json:"precip"`
	Code    int     `json:"code"`
}

// WeatherCheck is the archive sanity check for a candidate coordinate.
type WeatherCheck struct {
	Lat       float64      `json:"lat"`
	Lng       float64      `json:"lng"`
	Days      []WeatherDay `json:"days"`
	Summary   string       `json:"summary"`
	Plausible bool         `json:"plausible"`
	Note      string       `json:"note"`
}

// CheckWeather downloads the free Open-Meteo historical archive (no API key)
// around a date and compares it with the weather described in the analysis.
func CheckWeather(ctx context.Context, client *http.Client, lat, lng float64, date, description string) (*WeatherCheck, error) {
	if lat == 0 && lng == 0 {
		return nil, fmt.Errorf("no coordinates")
	}
	if client == nil {
		client = &http.Client{Timeout: 12 * time.Second}
	}
	start := time.Now().AddDate(0, 0, -7)
	if date != "" {
		if t, err := time.Parse("2006-01-02", date); err == nil {
			start = t
		}
	}
	end := start.AddDate(0, 0, 6)
	latest := time.Now().AddDate(0, 0, -2)
	if end.After(latest) {
		end = latest
	}
	if start.After(end) {
		start = end.AddDate(0, 0, -6)
	}

	q := url.Values{}
	q.Set("latitude", fmt.Sprintf("%.4f", lat))
	q.Set("longitude", fmt.Sprintf("%.4f", lng))
	q.Set("start_date", start.Format("2006-01-02"))
	q.Set("end_date", end.Format("2006-01-02"))
	q.Set("daily", "temperature_2m_max,temperature_2m_min,precipitation_sum,weather_code")
	q.Set("timezone", "auto")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"https://archive-api.open-meteo.com/v1/archive?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "geohunt/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("open-meteo: %s", resp.Status)
	}
	var payload struct {
		Error  bool   `json:"error"`
		Reason string `json:"reason"`
		Daily  struct {
			Time    []string  `json:"time"`
			TempMax []float64 `json:"temperature_2m_max"`
			TempMin []float64 `json:"temperature_2m_min"`
			Precip  []float64 `json:"precipitation_sum"`
			Code    []int     `json:"weather_code"`
		} `json:"daily"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload); err != nil {
		return nil, err
	}
	if payload.Error {
		return nil, fmt.Errorf("open-meteo: %s", payload.Reason)
	}

	check := &WeatherCheck{Lat: lat, Lng: lng}
	for i := range payload.Daily.Time {
		day := WeatherDay{Date: payload.Daily.Time[i]}
		if i < len(payload.Daily.TempMax) {
			day.TempMax = payload.Daily.TempMax[i]
		}
		if i < len(payload.Daily.TempMin) {
			day.TempMin = payload.Daily.TempMin[i]
		}
		if i < len(payload.Daily.Precip) {
			day.Precip = payload.Daily.Precip[i]
		}
		if i < len(payload.Daily.Code) {
			day.Code = payload.Daily.Code[i]
		}
		check.Days = append(check.Days, day)
	}
	if len(check.Days) == 0 {
		return nil, fmt.Errorf("open-meteo returned no days")
	}
	check.Summary, check.Plausible, check.Note = evaluateWeather(check.Days, description)
	return check, nil
}

func evaluateWeather(days []WeatherDay, description string) (summary string, plausible bool, note string) {
	desc := strings.ToLower(description)
	wantsSnow := strings.Contains(desc, "snow")
	wantsRain := strings.Contains(desc, "rain") || strings.Contains(desc, "wet") || strings.Contains(desc, "storm")
	wantsSun := strings.Contains(desc, "sun") || strings.Contains(desc, "clear") || strings.Contains(desc, "blue sky")
	wantsFog := strings.Contains(desc, "fog") || strings.Contains(desc, "mist")
	wantsHot := strings.Contains(desc, "hot") || strings.Contains(desc, "heat")
	wantsCold := strings.Contains(desc, "cold") || strings.Contains(desc, "freezing") || strings.Contains(desc, "winter")

	matched := false
	checked := false
	var parts []string
	for _, day := range days {
		parts = append(parts, fmt.Sprintf("%s max %.0f°C min %.0f°C precip %.1fmm code %d",
			day.Date, day.TempMax, day.TempMin, day.Precip, day.Code))
		snow := day.Code >= 71 && day.Code <= 77
		rain := day.Precip >= 0.5
		sun := day.Code <= 3
		fog := day.Code == 45 || day.Code == 48
		switch {
		case wantsSnow:
			checked = true
			matched = matched || snow
		case wantsRain:
			checked = true
			matched = matched || rain
		case wantsSun:
			checked = true
			matched = matched || sun
		case wantsFog:
			checked = true
			matched = matched || fog
		case wantsHot:
			checked = true
			matched = matched || day.TempMax >= 30
		case wantsCold:
			checked = true
			matched = matched || day.TempMin <= 0
		}
	}
	summary = strings.Join(parts, " · ")
	if !checked {
		note = "no weather descriptors in the analysis; the archive is shown for context only"
		return summary, false, note
	}
	if matched {
		note = "the historical weather around this date is consistent with the scene"
	} else {
		note = "the historical weather around this date does not clearly match the scene; treat this coordinate with lower confidence"
	}
	return summary, matched, note
}
