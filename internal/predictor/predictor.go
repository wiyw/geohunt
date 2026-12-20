// Package predictor runs optional local ML geolocation models (GeoCLIP,
// StreetCLIP, MegaLoc, ...) as external commands and turns their JSON into
// candidates. geohunt stays a single Go binary; the model runs in whatever
// runtime you already have.
package predictor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Prediction is one coordinate guessed by a local model.
type Prediction struct {
	Lat        float64 `json:"lat"`
	Lng        float64 `json:"lng"`
	Confidence float64 `json:"confidence"`
	Label      string  `json:"label,omitempty"`
}

// Predictor is a configured external model command.
type Predictor struct {
	Command []string
	Timeout time.Duration
}

// FromCommand parses a quoted command line such as
// `python3 scripts/geoclip_predict.py`.
func FromCommand(command string) (*Predictor, error) {
	words := splitCommand(command)
	if len(words) == 0 {
		return nil, errors.New("empty predictor command")
	}
	return &Predictor{Command: words, Timeout: 5 * time.Minute}, nil
}

// String is the command as configured.
func (p *Predictor) String() string {
	if p == nil {
		return ""
	}
	return strings.Join(p.Command, " ")
}

// Predict runs the command with the image path (or replaces a {} placeholder)
// and parses its JSON output.
func (p *Predictor) Predict(ctx context.Context, imagePath string) ([]Prediction, error) {
	if p == nil || len(p.Command) == 0 {
		return nil, errors.New("no predictor command configured")
	}
	if p.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, p.Timeout)
		defer cancel()
	}
	program := p.Command[0]
	args := append([]string{}, p.Command[1:]...)
	inserted := false
	for i, arg := range args {
		if strings.Contains(arg, "{}") {
			args[i] = strings.ReplaceAll(arg, "{}", imagePath)
			inserted = true
		}
	}
	if !inserted {
		args = append(args, imagePath)
	}
	cmd := exec.CommandContext(ctx, program, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail != "" {
			return nil, fmt.Errorf("%s failed: %v: %s", program, err, detail)
		}
		return nil, fmt.Errorf("%s failed: %w", program, err)
	}
	return Parse(out)
}

type rawPrediction struct {
	Lat        float64 `json:"lat"`
	Latitude   float64 `json:"latitude"`
	Lng        float64 `json:"lng"`
	Lon        float64 `json:"lon"`
	Longitude  float64 `json:"longitude"`
	Confidence float64 `json:"confidence"`
	Score      float64 `json:"score"`
	Prob       float64 `json:"prob"`
	Label      string  `json:"label"`
	Name       string  `json:"name"`
}

func (r rawPrediction) normalize() Prediction {
	lat := r.Lat
	if lat == 0 {
		lat = r.Latitude
	}
	lng := r.Lng
	if lng == 0 {
		lng = r.Lon
	}
	if lng == 0 {
		lng = r.Longitude
	}
	confidence := r.Confidence
	if confidence == 0 {
		confidence = r.Score
	}
	if confidence == 0 {
		confidence = r.Prob
	}
	label := r.Label
	if label == "" {
		label = r.Name
	}
	return Prediction{Lat: lat, Lng: lng, Confidence: confidence, Label: label}
}

// Parse accepts {"predictions": [...]}, a single prediction object, or an
// array of predictions.
func Parse(data []byte) ([]Prediction, error) {
	trimmed := bytes.TrimSpace(data)
	if index := bytes.IndexAny(trimmed, "{["); index >= 0 {
		trimmed = trimmed[index:]
	} else {
		return nil, errors.New("the predictor printed no JSON")
	}

	var envelope struct {
		Predictions []rawPrediction `json:"predictions"`
		rawPrediction
	}
	if err := json.Unmarshal(trimmed, &envelope); err == nil {
		out := normalizeAll(envelope.Predictions)
		if len(out) == 0 {
			single := envelope.rawPrediction.normalize()
			if single.Lat != 0 || single.Lng != 0 {
				out = []Prediction{single}
			}
		}
		if len(out) > 0 {
			return out, nil
		}
	}

	var list []rawPrediction
	if err := json.Unmarshal(trimmed, &list); err == nil {
		if out := normalizeAll(list); len(out) > 0 {
			return out, nil
		}
	}
	return nil, errors.New("the predictor JSON has no coordinates")
}

func normalizeAll(raw []rawPrediction) []Prediction {
	out := make([]Prediction, 0, len(raw))
	for _, item := range raw {
		prediction := item.normalize()
		if prediction.Lat == 0 && prediction.Lng == 0 {
			continue
		}
		if prediction.Lat < -90 || prediction.Lat > 90 || prediction.Lng < -180 || prediction.Lng > 180 {
			continue
		}
		out = append(out, prediction)
	}
	return out
}

// splitCommand splits a command line on spaces, honoring double quotes and
// backslash escapes inside them (Windows paths outside quotes keep their
// backslashes).
func splitCommand(s string) []string {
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
