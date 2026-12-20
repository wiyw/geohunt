package ingest

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"sort"
	"strconv"

	"github.com/wiyw/geohunt/internal/sysprobe"
)

// DopplerEstimate is the relative speed of a tonal source (a siren, horn or
// engine) inferred from the frequency shift as it passes.
//
// Doppler analysis cannot pinpoint a location: it measures motion. It is
// reported as corroborating evidence (for example to judge whether a scene is
// a busy road or to sanity-check a vehicle shot), never as a coordinate.
type DopplerEstimate struct {
	StartHz    float64 `json:"start_hz"`
	EndHz      float64 `json:"end_hz"`
	Seconds    float64 `json:"seconds"`
	SpeedMps   float64 `json:"speed_mps"`
	SpeedKmh   float64 `json:"speed_kmh"`
	Direction  string  `json:"direction"` // approaching or receding
	Confidence float64 `json:"confidence"`
}

// AudioAnalysis summarizes what the audio track of a video revealed.
type AudioAnalysis struct {
	Analyzed   bool             `json:"analyzed"`
	SampleRate int              `json:"sample_rate,omitempty"`
	Duration   float64          `json:"duration,omitempty"`
	PeakHz     float64          `json:"peak_hz,omitempty"`
	ToneFrames int              `json:"tone_frames,omitempty"`
	Doppler    *DopplerEstimate `json:"doppler,omitempty"`
	Notes      []string         `json:"notes,omitempty"`
}

const (
	audioSampleRate = 16000
	audioWindow     = 1024
	audioHop        = 256
	audioMaxSeconds = 90
	speedOfSound    = 343.0 // m/s in air at 20 C
)

// AnalyzeAudio extracts the audio track with ffmpeg and looks for a tonal
// source whose pitch drifts as it moves (the Doppler effect).
func AnalyzeAudio(ctx context.Context, mediaPath string) AudioAnalysis {
	samples, sampleRate, err := extractPCM(ctx, mediaPath)
	if err != nil {
		return AudioAnalysis{Notes: []string{"audio not analyzed: " + err.Error()}}
	}
	return AnalyzePCM(samples, sampleRate)
}

// AnalyzePCM runs the tone tracker and Doppler estimator over mono samples in
// [-1, 1].
func AnalyzePCM(samples []float64, sampleRate int) AudioAnalysis {
	analysis := AudioAnalysis{Analyzed: true, SampleRate: sampleRate}
	if sampleRate <= 0 || len(samples) < audioWindow {
		analysis.Notes = append(analysis.Notes, "audio too short for tone tracking")
		return analysis
	}
	analysis.Duration = float64(len(samples)) / float64(sampleRate)

	points := trackDominantTone(samples, sampleRate)
	analysis.ToneFrames = len(points)
	if len(points) > 0 {
		var sum float64
		for _, point := range points {
			sum += point.hz
		}
		analysis.PeakHz = sum / float64(len(points))
	}
	if len(points) < 12 {
		analysis.Notes = append(analysis.Notes,
			"no stable tonal source found; sirens, horns or engines would give a Doppler estimate")
		return analysis
	}
	estimate, ok := estimateDoppler(points)
	if !ok {
		analysis.Notes = append(analysis.Notes,
			"a tone was tracked but its pitch did not shift consistently enough for a Doppler estimate")
		return analysis
	}
	analysis.Doppler = &estimate
	analysis.Notes = append(analysis.Notes, fmt.Sprintf(
		"Doppler shift %.1f Hz -> %.1f Hz over %.1f s: the tonal source was %s at about %.1f m/s (%.0f km/h). This is motion, not a location.",
		estimate.StartHz, estimate.EndHz, estimate.Seconds, estimate.Direction,
		estimate.SpeedMps, estimate.SpeedKmh))
	return analysis
}

func extractPCM(ctx context.Context, mediaPath string) ([]float64, int, error) {
	ffmpeg, ok := sysprobe.Look("ffmpeg")
	if !ok {
		return nil, 0, errors.New("ffmpeg is not installed")
	}
	args := []string{
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-i", mediaPath,
		"-vn", "-ac", "1", "-ar", strconv.Itoa(audioSampleRate),
		"-t", strconv.Itoa(audioMaxSeconds),
		"-f", "s16le", "-",
	}
	out, err := exec.CommandContext(ctx, ffmpeg, args...).Output()
	if err != nil {
		return nil, 0, errors.New("the media has no readable audio track")
	}
	samples := make([]float64, 0, len(out)/2)
	for i := 0; i+1 < len(out); i += 2 {
		samples = append(samples, float64(int16(binary.LittleEndian.Uint16(out[i:])))/32768)
	}
	if len(samples) == 0 {
		return nil, 0, errors.New("the audio track is empty")
	}
	return samples, audioSampleRate, nil
}

type tonePoint struct {
	time float64
	hz   float64
}

// trackDominantTone finds the strongest spectral peak per frame, keeping only
// frames where the peak stands out from the rest of the band.
func trackDominantTone(samples []float64, sampleRate int) []tonePoint {
	window := make([]float64, audioWindow)
	for i := range window {
		window[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(audioWindow-1))
	}
	binHz := float64(sampleRate) / float64(audioWindow)
	minBin := int(150 / binHz)
	maxBin := int(3000 / binHz)
	if maxBin >= audioWindow/2 {
		maxBin = audioWindow/2 - 2
	}

	var points []tonePoint
	frame := make([]complex128, audioWindow)
	for start := 0; start+audioWindow <= len(samples); start += audioHop {
		for i := 0; i < audioWindow; i++ {
			frame[i] = complex(samples[start+i]*window[i], 0)
		}
		fft(frame)
		magnitudes := make([]float64, audioWindow/2)
		var mean float64
		for i := 0; i < audioWindow/2; i++ {
			magnitudes[i] = math.Hypot(real(frame[i]), imag(frame[i]))
			if i >= minBin && i <= maxBin {
				mean += magnitudes[i]
			}
		}
		mean /= float64(maxBin - minBin + 1)

		peakBin := 0
		peakMag := 0.0
		for i := minBin; i <= maxBin; i++ {
			if magnitudes[i] > peakMag {
				peakMag = magnitudes[i]
				peakBin = i
			}
		}
		if peakBin <= 1 || peakBin >= audioWindow/2-1 || peakMag < mean*6 || peakMag == 0 {
			continue
		}
		alpha := math.Log(magnitudes[peakBin-1] + 1e-12)
		beta := math.Log(peakMag + 1e-12)
		gamma := math.Log(magnitudes[peakBin+1] + 1e-12)
		denom := alpha - 2*beta + gamma
		offset := 0.0
		if math.Abs(denom) > 1e-12 {
			offset = 0.5 * (alpha - gamma) / denom
		}
		if offset > 1 {
			offset = 1
		} else if offset < -1 {
			offset = -1
		}
		points = append(points, tonePoint{
			time: float64(start+audioWindow/2) / float64(sampleRate),
			hz:   (float64(peakBin) + offset) * binHz,
		})
	}
	return points
}

// estimateDoppler compares the highest and lowest pitch of a smoothed track.
// With a stationary observer and a source passing at speed v:
//
//	f_max = f0 / (1 - v/c)   f_min = f0 / (1 + v/c)
//
// so v = c * (f_max - f_min) / (f_max + f_min), independent of the source
// frequency - which is exactly why a siren works without knowing its pitch.
func estimateDoppler(points []tonePoint) (DopplerEstimate, bool) {
	sort.Slice(points, func(i, j int) bool { return points[i].time < points[j].time })
	smoothed := medianFilter(points, 5)
	if len(smoothed) < 8 {
		return DopplerEstimate{}, false
	}
	maxIndex, minIndex := 0, 0
	for i, point := range smoothed {
		if point.hz > smoothed[maxIndex].hz {
			maxIndex = i
		}
		if point.hz < smoothed[minIndex].hz {
			minIndex = i
		}
	}
	high := smoothed[maxIndex]
	low := smoothed[minIndex]
	if math.Abs(high.time-low.time) < 0.2 {
		return DopplerEstimate{}, false
	}
	if high.hz < low.hz {
		high, low = low, high
	}
	ratio := high.hz / low.hz
	if ratio < 1.004 || ratio > 1.5 {
		return DopplerEstimate{}, false
	}
	speed := speedOfSound * (ratio - 1) / (ratio + 1)
	direction := "approaching"
	if maxIndex < minIndex {
		direction = "receding"
	}
	seconds := math.Abs(high.time - low.time)
	shift := (ratio - 1) / (ratio + 1)
	confidence := math.Min(0.75, shift*8) * math.Min(1, float64(len(smoothed))/40)
	if confidence < 0.03 {
		return DopplerEstimate{}, false
	}
	return DopplerEstimate{
		StartHz:    low.hz,
		EndHz:      high.hz,
		Seconds:    seconds,
		SpeedMps:   speed,
		SpeedKmh:   speed * 3.6,
		Direction:  direction,
		Confidence: confidence,
	}, true
}

func medianFilter(points []tonePoint, width int) []tonePoint {
	if width < 3 {
		return points
	}
	half := width / 2
	out := make([]tonePoint, 0, len(points))
	scratch := make([]float64, 0, width)
	for i := range points {
		scratch = scratch[:0]
		for j := i - half; j <= i+half; j++ {
			if j >= 0 && j < len(points) {
				scratch = append(scratch, points[j].hz)
			}
		}
		sort.Float64s(scratch)
		out = append(out, tonePoint{time: points[i].time, hz: scratch[len(scratch)/2]})
	}
	return out
}

// fft is an in-place iterative radix-2 Cooley-Tukey transform.
func fft(a []complex128) {
	n := len(a)
	if n&(n-1) != 0 {
		return
	}
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			a[i], a[j] = a[j], a[i]
		}
	}
	for length := 2; length <= n; length <<= 1 {
		angle := -2 * math.Pi / float64(length)
		wlen := complex(math.Cos(angle), math.Sin(angle))
		for i := 0; i < n; i += length {
			w := complex(1, 0)
			for j := 0; j < length/2; j++ {
				u := a[i+j]
				v := a[i+j+length/2] * w
				a[i+j] = u + v
				a[i+j+length/2] = u - v
				w *= wlen
			}
		}
	}
}
