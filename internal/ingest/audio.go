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
	CPATime    float64 `json:"cpa_time,omitempty"` // seconds from the start of the audio

	// CPA is the closest point of approach: the slant distance to the source
	// when it passed the listener. It comes from the steepness of the curve.
	ClosestApproachMeters float64 `json:"closest_approach_m,omitempty"`
	CPAConfidence         float64 `json:"cpa_confidence,omitempty"`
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
	samples, sampleRate, err := extractPCM(ctx, mediaPath, audioMaxSeconds)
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

	points := TrackTones(samples, sampleRate)
	analysis.ToneFrames = len(points)
	if len(points) > 0 {
		var sum float64
		for _, point := range points {
			sum += point.Hz
		}
		analysis.PeakHz = sum / float64(len(points))
	}
	if len(points) < 12 {
		analysis.Notes = append(analysis.Notes,
			"no stable tonal source found; sirens, horns or engines would give a Doppler estimate")
		return analysis
	}
	estimate, ok := EstimateDoppler(points)
	if !ok {
		analysis.Notes = append(analysis.Notes,
			"a tone was tracked but its pitch did not shift consistently enough for a Doppler estimate")
		return analysis
	}
	analysis.Doppler = &estimate
	note := fmt.Sprintf(
		"Doppler shift %.1f Hz -> %.1f Hz over %.1f s: the tonal source was %s at about %.1f m/s (%.0f km/h).",
		estimate.StartHz, estimate.EndHz, estimate.Seconds, estimate.Direction,
		estimate.SpeedMps, estimate.SpeedKmh)
	if estimate.ClosestApproachMeters > 0 {
		note += fmt.Sprintf(" The curve's steepness puts its closest approach at roughly %.0f m slant distance.",
			estimate.ClosestApproachMeters)
	}
	note += " This is motion, not a location."
	analysis.Notes = append(analysis.Notes, note)
	return analysis
}

// ExtractAudioSamples decodes up to 90 seconds of a media file's audio track
// to mono float samples.
func ExtractAudioSamples(ctx context.Context, mediaPath string) ([]float64, int, error) {
	return ExtractAudioSamplesWindow(ctx, mediaPath, audioMaxSeconds)
}

// ExtractAudioSamplesWindow decodes up to maxSeconds of audio; 0 means the
// whole track (long recordings are slow to analyze but bounded by the file).
func ExtractAudioSamplesWindow(ctx context.Context, mediaPath string, maxSeconds int) ([]float64, int, error) {
	return extractPCM(ctx, mediaPath, maxSeconds)
}

func extractPCM(ctx context.Context, mediaPath string, maxSeconds int) ([]float64, int, error) {
	ffmpeg, ok := sysprobe.Look("ffmpeg")
	if !ok {
		return nil, 0, errors.New("ffmpeg is not installed")
	}
	args := []string{
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-i", mediaPath,
		"-vn", "-ac", "1", "-ar", strconv.Itoa(audioSampleRate),
	}
	if maxSeconds > 0 {
		args = append(args, "-t", strconv.Itoa(maxSeconds))
	}
	args = append(args, "-f", "s16le", "-")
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

// TonePoint is one frame of a tracked tonal curve.
type TonePoint struct {
	Time float64 `json:"time"`
	Hz   float64 `json:"hz"`
}

// ToneBand limits which frequencies are tracked. Aircraft propellers and
// rotors live low; sirens and engines spread higher.
type ToneBand struct {
	MinHz float64
	MaxHz float64
}

// TrackTones tracks the dominant tone in the default 150-3000 Hz band.
func TrackTones(samples []float64, sampleRate int) []TonePoint {
	return TrackTonesInBand(samples, sampleRate, ToneBand{MinHz: 150, MaxHz: 3000})
}

// TrackTonesInBand finds the strongest spectral peak per frame, keeping only
// frames where the peak stands out from the rest of the band.
func TrackTonesInBand(samples []float64, sampleRate int, band ToneBand) []TonePoint {
	if band.MinHz <= 0 {
		band.MinHz = 150
	}
	if band.MaxHz <= 0 || band.MaxHz > float64(sampleRate)/2 {
		band.MaxHz = float64(sampleRate) / 2
	}
	window := make([]float64, audioWindow)
	for i := range window {
		window[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(audioWindow-1))
	}
	binHz := float64(sampleRate) / float64(audioWindow)
	minBin := int(band.MinHz / binHz)
	maxBin := int(band.MaxHz / binHz)
	if minBin < 1 {
		minBin = 1
	}
	if maxBin >= audioWindow/2 {
		maxBin = audioWindow/2 - 2
	}
	if maxBin <= minBin {
		return nil
	}

	var points []TonePoint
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
		points = append(points, TonePoint{
			Time: float64(start+audioWindow/2) / float64(sampleRate),
			Hz:   (float64(peakBin) + offset) * binHz,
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
// EstimateDoppler fits speed, direction and closest-approach distance to a
// tracked tonal curve.
func EstimateDoppler(points []TonePoint) (DopplerEstimate, bool) {
	sort.Slice(points, func(i, j int) bool { return points[i].Time < points[j].Time })
	smoothed := medianFilter(points, 5)
	if len(smoothed) < 8 {
		return DopplerEstimate{}, false
	}
	maxIndex, minIndex := 0, 0
	for i, point := range smoothed {
		if point.Hz > smoothed[maxIndex].Hz {
			maxIndex = i
		}
		if point.Hz < smoothed[minIndex].Hz {
			minIndex = i
		}
	}
	high := smoothed[maxIndex]
	low := smoothed[minIndex]
	if math.Abs(high.Time-low.Time) < 0.2 {
		return DopplerEstimate{}, false
	}
	if high.Hz < low.Hz {
		high, low = low, high
	}
	ratio := high.Hz / low.Hz
	// Aircraft at 100 m/s already shift an octave-ish; harmonics can fake a
	// factor of two, so cap where a real source becomes implausible.
	if ratio < 1.004 || ratio > 2.2 {
		return DopplerEstimate{}, false
	}
	speed := speedOfSound * (ratio - 1) / (ratio + 1)
	direction := "approaching"
	if maxIndex < minIndex {
		direction = "receding"
	}
	seconds := math.Abs(high.Time - low.Time)
	shift := (ratio - 1) / (ratio + 1)
	confidence := math.Min(0.75, shift*8) * math.Min(1, float64(len(smoothed))/40)
	if confidence < 0.03 {
		return DopplerEstimate{}, false
	}
	estimate := DopplerEstimate{
		StartHz:    low.Hz,
		EndHz:      high.Hz,
		Seconds:    seconds,
		SpeedMps:   speed,
		SpeedKmh:   speed * 3.6,
		Direction:  direction,
		Confidence: confidence,
	}
	distance, cpaConfidence, cpaTime, ok := estimateCPA(smoothed, speed)
	estimate.CPATime = cpaTime
	if ok {
		estimate.ClosestApproachMeters = distance
		estimate.CPAConfidence = cpaConfidence
	}
	return estimate, true
}

// estimateCPA fits the flyby model to the tracked curve. The steepness at
// closest approach gives the slant distance (d = f0*v^2/(c*|slope|)); a grid
// over d checks that the Doppler shape explains the curve clearly better than
// a straight line, so a plain frequency sweep is rejected.
func estimateCPA(points []TonePoint, speed float64) (float64, float64, float64, bool) {
	if speed <= 0 || len(points) < 10 {
		return 0, 0, 0, false
	}
	maxIndex, minIndex := 0, 0
	for i, point := range points {
		if point.Hz > points[maxIndex].Hz {
			maxIndex = i
		}
		if point.Hz < points[minIndex].Hz {
			minIndex = i
		}
	}
	high, low := points[maxIndex], points[minIndex]
	if high.Hz <= low.Hz {
		high, low = low, high
	}
	f0 := math.Sqrt(high.Hz * low.Hz * (1 - (speed/speedOfSound)*(speed/speedOfSound)))

	from, to := maxIndex, minIndex
	if from > to {
		from, to = to, from
	}
	tCPA := points[from].Time
	found := false
	for i := from; i < to; i++ {
		a, b := points[i], points[i+1]
		if (a.Hz-f0)*(b.Hz-f0) <= 0 && b.Time > a.Time {
			fraction := 0.0
			if b.Hz != a.Hz {
				fraction = (f0 - a.Hz) / (b.Hz - a.Hz)
			}
			tCPA = a.Time + fraction*(b.Time-a.Time)
			found = true
			break
		}
	}
	if !found {
		tCPA = (high.Time + low.Time) / 2
	}

	linearError := linearFitError(points)
	if linearError <= 0 {
		linearError = 1e-9
	}
	bestDistance := 0.0
	bestError := math.MaxFloat64
	for i := 0; i < 60; i++ {
		d := 3 * math.Pow(50000.0/3.0, float64(i)/59)
		err := dopplerFitError(points, speed, tCPA, d)
		if err < bestError {
			bestError = err
			bestDistance = d
		}
	}
	if bestDistance <= 3 || bestDistance >= 50000 {
		return 0, 0, tCPA, false
	}
	improvement := 1 - bestError/linearError
	if bestError > 0.02 || improvement < 0.15 {
		return 0, 0, tCPA, false
	}
	cpaConfidence := math.Min(0.7, improvement*1.5) * math.Min(1, float64(len(points))/60)
	return bestDistance, cpaConfidence, tCPA, true
}

func median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64{}, values...)
	sort.Float64s(sorted)
	return sorted[len(sorted)/2]
}

func linearFitError(points []TonePoint) float64 {
	var n, sx, sy, sxx, sxy float64
	for _, point := range points {
		n++
		sx += point.Time
		sy += point.Hz
		sxx += point.Time * point.Time
		sxy += point.Time * point.Hz
	}
	denominator := n*sxx - sx*sx
	if math.Abs(denominator) < 1e-12 {
		return 1
	}
	a := (n*sxy - sx*sy) / denominator
	b := (sy - a*sx) / n
	relative := make([]float64, 0, len(points))
	for _, point := range points {
		predicted := a*point.Time + b
		if predicted == 0 {
			continue
		}
		relative = append(relative, math.Abs(point.Hz-predicted)/math.Abs(predicted))
	}
	return median(relative)
}

func dopplerFitError(points []TonePoint, speed, tCPA, distance float64) float64 {
	gains := make([]float64, len(points))
	var sxy, sgg float64
	for i, point := range points {
		dt := point.Time - tCPA
		rangeRate := -speed * speed * dt / math.Sqrt(speed*speed*dt*dt+distance*distance)
		gains[i] = 1 / (1 - rangeRate/speedOfSound)
		sxy += point.Hz * gains[i]
		sgg += gains[i] * gains[i]
	}
	if sgg == 0 {
		return 1
	}
	f0 := sxy / sgg
	relative := make([]float64, 0, len(points))
	for i, point := range points {
		predicted := f0 * gains[i]
		if predicted == 0 {
			continue
		}
		relative = append(relative, math.Abs(point.Hz-predicted)/math.Abs(predicted))
	}
	return median(relative)
}

func medianFilter(points []TonePoint, width int) []TonePoint {
	if width < 3 {
		return points
	}
	half := width / 2
	out := make([]TonePoint, 0, len(points))
	scratch := make([]float64, 0, width)
	for i := range points {
		scratch = scratch[:0]
		for j := i - half; j <= i+half; j++ {
			if j >= 0 && j < len(points) {
				scratch = append(scratch, points[j].Hz)
			}
		}
		sort.Float64s(scratch)
		out = append(out, TonePoint{Time: points[i].Time, Hz: scratch[len(scratch)/2]})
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
