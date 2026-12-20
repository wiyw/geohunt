package solvers

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// SolarPosition is the sun's position at one place and instant.
type SolarPosition struct {
	Elevation float64 `json:"elevation"`
	Azimuth   float64 `json:"azimuth"`
}

// SubsolarPoint returns where the sun is overhead at t (NOAA approximation,
// accurate to about 0.01 degrees).
func SubsolarPoint(t time.Time) (lat, lon float64) {
	declination, eqTime := solarTerms(t)
	utc := t.UTC()
	hours := float64(utc.Hour()) + float64(utc.Minute())/60 + float64(utc.Second())/3600
	lon = 15 * (12 - hours - eqTime/60)
	return declination, normalizeLon(lon)
}

// solarTerms returns the solar declination in degrees and the equation of
// time in minutes.
func solarTerms(t time.Time) (declinationDeg, eqTimeMin float64) {
	utc := t.UTC()
	gamma := 2 * math.Pi / 365 * (float64(utc.YearDay()) - 1 + (float64(utc.Hour())-12)/24)
	decl := 0.006918 -
		0.399912*math.Cos(gamma) + 0.070257*math.Sin(gamma) -
		0.006758*math.Cos(2*gamma) + 0.000907*math.Sin(2*gamma) -
		0.002697*math.Cos(3*gamma) + 0.00148*math.Sin(3*gamma)
	eq := 229.18 * (0.000075 +
		0.001868*math.Cos(gamma) - 0.032077*math.Sin(gamma) -
		0.014615*math.Cos(2*gamma) - 0.040849*math.Sin(2*gamma))
	return decl * 180 / math.Pi, eq
}

// SunPosition computes elevation and azimuth (from north, clockwise) at a
// place and instant.
func SunPosition(lat, lng float64, t time.Time) SolarPosition {
	declinationDeg, eqTime := solarTerms(t)
	utc := t.UTC()
	hours := float64(utc.Hour()) + float64(utc.Minute())/60 + float64(utc.Second())/3600
	localSolar := hours + lng/15 + eqTime/60
	for localSolar < 0 {
		localSolar += 24
	}
	for localSolar >= 24 {
		localSolar -= 24
	}
	hourAngle := (localSolar - 12) * 15 * math.Pi / 180
	decl := declinationDeg * math.Pi / 180
	phi := lat * math.Pi / 180

	east := -math.Cos(decl) * math.Sin(hourAngle)
	north := math.Sin(decl)*math.Cos(phi) - math.Cos(decl)*math.Cos(hourAngle)*math.Sin(phi)
	up := math.Sin(decl)*math.Sin(phi) + math.Cos(decl)*math.Cos(hourAngle)*math.Cos(phi)

	elevation := math.Asin(math.Max(-1, math.Min(1, up))) * 180 / math.Pi
	azimuth := math.Atan2(east, north) * 180 / math.Pi
	return SolarPosition{Elevation: elevation, Azimuth: math.Mod(azimuth+360, 360)}
}

// CompassAzimuth turns a direction such as "north-east" or "SW" into a
// bearing in degrees. It reports false when the text is not a compass
// direction.
func CompassAzimuth(direction string) (float64, bool) {
	words := strings.FieldsFunc(strings.ToLower(direction), func(r rune) bool {
		return r == ' ' || r == '-' || r == ',' || r == '/' || r == '(' || r == ')'
	})
	hasNorth, hasSouth, hasEast, hasWest := false, false, false, false
	for _, word := range words {
		switch word {
		case "north", "n", "nne", "nnw":
			hasNorth = true
		case "south", "s", "sse", "ssw":
			hasSouth = true
		case "east", "e":
			hasEast = true
		case "west", "w":
			hasWest = true
		case "ne", "northeast":
			hasNorth, hasEast = true, true
		case "nw", "northwest":
			hasNorth, hasWest = true, true
		case "se", "southeast":
			hasSouth, hasEast = true, true
		case "sw", "southwest":
			hasSouth, hasWest = true, true
		}
	}
	if hasNorth && hasSouth {
		return 0, false
	}
	if !hasNorth && !hasSouth && !hasEast && !hasWest {
		return 0, false
	}
	north := 0.0
	switch {
	case hasNorth:
		north = 1
	case hasSouth:
		north = -1
	}
	east := 0.0
	switch {
	case hasEast:
		east = 1
	case hasWest:
		east = -1
	}
	azimuth := math.Atan2(east, north) * 180 / math.Pi
	return math.Mod(azimuth+360, 360), true
}

// ShadowElevation is the sun elevation implied by a shadow length divided by
// the height of the object casting it.
func ShadowElevation(ratio float64) float64 {
	if ratio <= 0 {
		return 90
	}
	return math.Atan(1/ratio) * 180 / math.Pi
}

// SolarRing returns the points on Earth where the sun has the given elevation
// at t, restricted to the arc where its azimuth also matches the observed
// shadow direction (shadow azimuth plus 180 degrees). This is the Shadow
// Finder locus: a ring cut down to an arc.
func SolarRing(t time.Time, elevationDeg, shadowAzimuthDeg, azimuthTolerance float64) []Candidate {
	if elevationDeg <= 0 || elevationDeg >= 90 {
		return nil
	}
	subLat, subLon := SubsolarPoint(t)
	angularRadius := 90 - elevationDeg
	sunAzimuth := math.Mod(shadowAzimuthDeg+180, 360)
	var out []Candidate
	for bearing := 0.0; bearing < 360; bearing += 2 {
		lat, lng := destinationPoint(subLat, subLon, bearing, angularRadius)
		position := SunPosition(lat, lng, t)
		diff := angularDifference(position.Azimuth, sunAzimuth)
		if diff > azimuthTolerance {
			continue
		}
		confidence := 0.30 + 0.12*(1-diff/math.Max(azimuthTolerance, 1))
		out = append(out, Candidate{
			Source:       "solar",
			Name:         fmt.Sprintf("Shadow geometry point (sun %.0f°)", position.Elevation),
			Lat:          lat,
			Lng:          lng,
			Confidence:   confidence,
			RadiusMeters: 40000,
			Reasoning: fmt.Sprintf("sun elevation %.0f° and azimuth %.0f° match the shadow direction at %s UTC",
				position.Elevation, position.Azimuth, t.UTC().Format("2006-01-02 15:04")),
		})
		if len(out) >= 24 {
			break
		}
	}
	return out
}

// SolarConsistency scores a candidate against an observed shadow at a known
// instant. The positive or negative delta is added to the candidate's
// confidence.
func SolarConsistency(lat, lng float64, t time.Time, elevationDeg, shadowAzimuthDeg float64) (float64, string) {
	position := SunPosition(lat, lng, t)
	sunAzimuth := math.Mod(shadowAzimuthDeg+180, 360)
	azDiff := angularDifference(position.Azimuth, sunAzimuth)
	elevationDiff := math.Abs(position.Elevation - elevationDeg)
	switch {
	case azDiff <= 25 && elevationDiff <= 20:
		return 0.05, fmt.Sprintf("sun position matches the shadows (azimuth off %.0f°, elevation off %.0f°)", azDiff, elevationDiff)
	case azDiff > 100 || elevationDiff > 40:
		return -0.06, fmt.Sprintf("sun position conflicts with the shadows (azimuth off %.0f°, elevation off %.0f°)", azDiff, elevationDiff)
	}
	return 0, ""
}

// AzimuthConsistency is the weaker check when only the shadow direction is
// known, not its length.
func AzimuthConsistency(lat, lng float64, t time.Time, shadowAzimuthDeg float64) (float64, string) {
	position := SunPosition(lat, lng, t)
	sunAzimuth := math.Mod(shadowAzimuthDeg+180, 360)
	azDiff := angularDifference(position.Azimuth, sunAzimuth)
	switch {
	case azDiff <= 25:
		return 0.03, fmt.Sprintf("sun azimuth matches the shadow direction (off %.0f°)", azDiff)
	case azDiff > 100:
		return -0.04, fmt.Sprintf("sun azimuth conflicts with the shadow direction (off %.0f°)", azDiff)
	}
	return 0, ""
}

// MaxSolarElevation is the highest the sun reaches at lat on the given day.
func MaxSolarElevation(lat float64, date time.Time) float64 {
	declination, _ := SubsolarPoint(date)
	return 90 - math.Abs(lat-declination)
}

func destinationPoint(lat, lon, bearingDeg, distanceDeg float64) (float64, float64) {
	phi1 := lat * math.Pi / 180
	lambda1 := lon * math.Pi / 180
	theta := bearingDeg * math.Pi / 180
	delta := distanceDeg * math.Pi / 180
	phi2 := math.Asin(math.Sin(phi1)*math.Cos(delta) + math.Cos(phi1)*math.Sin(delta)*math.Cos(theta))
	lambda2 := lambda1 + math.Atan2(
		math.Sin(theta)*math.Sin(delta)*math.Cos(phi1),
		math.Cos(delta)-math.Sin(phi1)*math.Sin(phi2))
	return phi2 * 180 / math.Pi, normalizeLon(lambda2 * 180 / math.Pi)
}

func angularDifference(a, b float64) float64 {
	diff := math.Mod(math.Abs(a-b), 360)
	if diff > 180 {
		diff = 360 - diff
	}
	return diff
}

func normalizeLon(lon float64) float64 {
	for lon < -180 {
		lon += 360
	}
	for lon > 180 {
		lon -= 360
	}
	return lon
}
