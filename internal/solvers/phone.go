package solvers

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/nyaruka/phonenumbers"
)

// Centroid is an approximate center for a country.
type Centroid struct {
	Code string
	Name string
	Lat  float64
	Lng  float64
}

var countryCentroids = map[string]Centroid{
	"AR": {"AR", "Argentina", -38.4161, -63.6167},
	"AT": {"AT", "Austria", 47.5162, 14.5501},
	"AU": {"AU", "Australia", -25.2744, 133.7751},
	"BE": {"BE", "Belgium", 50.5039, 4.4699},
	"BG": {"BG", "Bulgaria", 42.7339, 25.4858},
	"BR": {"BR", "Brazil", -14.2350, -51.9253},
	"CA": {"CA", "Canada", 56.1304, -106.3468},
	"CH": {"CH", "Switzerland", 46.8182, 8.2275},
	"CL": {"CL", "Chile", -35.6751, -71.5430},
	"CN": {"CN", "China", 35.8617, 104.1954},
	"CO": {"CO", "Colombia", 4.5709, -74.2973},
	"CZ": {"CZ", "Czechia", 49.8175, 15.4730},
	"DE": {"DE", "Germany", 51.1657, 10.4515},
	"DK": {"DK", "Denmark", 56.2639, 9.5018},
	"EE": {"EE", "Estonia", 58.5953, 25.0136},
	"EG": {"EG", "Egypt", 26.8206, 30.8025},
	"ES": {"ES", "Spain", 40.4637, -3.7492},
	"FI": {"FI", "Finland", 61.9241, 25.7482},
	"FR": {"FR", "France", 46.2276, 2.2137},
	"GB": {"GB", "United Kingdom", 55.3781, -3.4360},
	"GR": {"GR", "Greece", 39.0742, 21.8243},
	"HK": {"HK", "Hong Kong", 22.3193, 114.1694},
	"HR": {"HR", "Croatia", 45.1000, 15.2000},
	"HU": {"HU", "Hungary", 47.1625, 19.5033},
	"ID": {"ID", "Indonesia", -0.7893, 113.9213},
	"IE": {"IE", "Ireland", 53.1424, -7.6921},
	"IL": {"IL", "Israel", 31.0461, 34.8516},
	"IN": {"IN", "India", 20.5937, 78.9629},
	"IS": {"IS", "Iceland", 64.9631, -19.0208},
	"IT": {"IT", "Italy", 41.8719, 12.5674},
	"JP": {"JP", "Japan", 36.2048, 138.2529},
	"KE": {"KE", "Kenya", -0.0236, 37.9062},
	"KR": {"KR", "South Korea", 35.9078, 127.7669},
	"LT": {"LT", "Lithuania", 55.1694, 23.8813},
	"LU": {"LU", "Luxembourg", 49.8153, 6.1296},
	"LV": {"LV", "Latvia", 56.8796, 24.6032},
	"MA": {"MA", "Morocco", 31.7917, -7.0926},
	"MX": {"MX", "Mexico", 23.6345, -102.5528},
	"MY": {"MY", "Malaysia", 4.2105, 101.9758},
	"NG": {"NG", "Nigeria", 9.0820, 8.6753},
	"NL": {"NL", "Netherlands", 52.1326, 5.2913},
	"NO": {"NO", "Norway", 60.4720, 8.4689},
	"NZ": {"NZ", "New Zealand", -40.9006, 174.8860},
	"PE": {"PE", "Peru", -9.1900, -75.0152},
	"PH": {"PH", "Philippines", 12.8797, 121.7740},
	"PK": {"PK", "Pakistan", 30.3753, 69.3451},
	"PL": {"PL", "Poland", 51.9194, 19.1451},
	"PT": {"PT", "Portugal", 39.3999, -8.2245},
	"RO": {"RO", "Romania", 45.9432, 24.9668},
	"RS": {"RS", "Serbia", 44.0165, 21.0059},
	"RU": {"RU", "Russia", 61.5240, 105.3188},
	"SA": {"SA", "Saudi Arabia", 23.8859, 45.0792},
	"SE": {"SE", "Sweden", 60.1282, 18.6435},
	"SG": {"SG", "Singapore", 1.3521, 103.8198},
	"SI": {"SI", "Slovenia", 46.1512, 14.9955},
	"SK": {"SK", "Slovakia", 48.6690, 19.6990},
	"TH": {"TH", "Thailand", 15.8700, 100.9925},
	"TR": {"TR", "Turkey", 38.9637, 35.2433},
	"TW": {"TW", "Taiwan", 23.6978, 120.9605},
	"UA": {"UA", "Ukraine", 48.3794, 31.1656},
	"US": {"US", "United States", 39.8283, -98.5795},
	"UY": {"UY", "Uruguay", -32.5228, -55.7658},
	"VN": {"VN", "Vietnam", 14.0583, 108.2772},
	"ZA": {"ZA", "South Africa", -30.5595, 22.9375},
	"AE": {"AE", "United Arab Emirates", 23.4241, 53.8478},
	"AM": {"AM", "Armenia", 40.0691, 45.0382},
	"AZ": {"AZ", "Azerbaijan", 40.1431, 47.5769},
	"BD": {"BD", "Bangladesh", 23.6850, 90.3563},
	"ET": {"ET", "Ethiopia", 9.1450, 40.4897},
	"GE": {"GE", "Georgia", 42.3154, 43.3569},
	"KH": {"KH", "Cambodia", 12.5657, 104.9910},
	"KZ": {"KZ", "Kazakhstan", 48.0196, 66.9237},
	"LA": {"LA", "Laos", 19.8563, 102.4955},
	"LK": {"LK", "Sri Lanka", 7.8731, 80.7718},
	"MM": {"MM", "Myanmar", 21.9162, 95.9560},
	"MN": {"MN", "Mongolia", 46.8625, 103.8467},
	"NP": {"NP", "Nepal", 28.3949, 84.1240},
	"EU": {"EU", "Eurozone", 50.8503, 4.3517},
}

var countryAliases = map[string]string{
	"usa": "US", "u.s.": "US", "u.s.a.": "US", "america": "US",
	"united states of america": "US",
	"uk":                       "GB", "u.k.": "GB", "england": "GB", "scotland": "GB",
	"wales": "GB", "britain": "GB", "great britain": "GB",
	"uae": "AE", "holland": "NL", "czech republic": "CZ",
	"south korea": "KR", "korea": "KR", "republic of ireland": "IE",
	"russian federation": "RU", "viet nam": "VN",
}

// CountryCentroid looks up a country by ISO code, English name or alias.
func CountryCentroid(codeOrName string) (Centroid, bool) {
	needle := strings.TrimSpace(codeOrName)
	if needle == "" {
		return Centroid{}, false
	}
	upper := strings.ToUpper(needle)
	if c, ok := countryCentroids[upper]; ok {
		return c, true
	}
	if code, ok := countryAliases[strings.ToLower(needle)]; ok {
		if c, ok := countryCentroids[code]; ok {
			return c, true
		}
	}
	for _, c := range countryCentroids {
		if strings.EqualFold(c.Name, needle) {
			return c, true
		}
	}
	// Partial names ("Korea" -> "South Korea") need word boundaries, so
	// "Niger" never resolves to "Nigeria". The longest match wins.
	lower := strings.ToLower(needle)
	var best Centroid
	bestLength := 0
	for _, c := range countryCentroids {
		if c.Code == "EU" {
			continue
		}
		name := strings.ToLower(c.Name)
		if mentionsWord(name, lower) && len(name) > bestLength {
			best, bestLength = c, len(name)
		}
	}
	if bestLength > 0 {
		return best, true
	}
	return Centroid{}, false
}

var phoneLikeRe = regexp.MustCompile(`\+?\d[\d ()./-]{5,}\d`)

// PhoneCandidates finds phone numbers in text and maps their country calling
// code to a country centroid. It is fully offline.
func PhoneCandidates(text string) []Candidate {
	return PhoneCandidatesInRegion(text, "")
}

// PhoneCandidatesInRegion is PhoneCandidates with a region hint (ISO code)
// used to interpret local-format numbers such as "(415) 555-0132".
func PhoneCandidatesInRegion(text, region string) []Candidate {
	text = strings.TrimSpace(text)
	if len(text) < 6 {
		return nil
	}
	seen := map[string]bool{}
	var out []Candidate
	for _, raw := range phoneLikeRe.FindAllString(text, -1) {
		normalized := normalizePhone(raw)
		if normalized == "" {
			continue
		}
		parseRegion := "ZZ"
		if region != "" && !strings.HasPrefix(normalized, "+") {
			parseRegion = strings.ToUpper(region)
		}
		number, err := phonenumbers.Parse(normalized, parseRegion)
		if err != nil || !phonenumbers.IsValidNumber(number) {
			continue
		}
		formatted := phonenumbers.Format(number, phonenumbers.INTERNATIONAL)
		if seen[formatted] {
			continue
		}
		seen[formatted] = true
		numberRegion := phonenumbers.GetRegionCodeForNumber(number)
		if numberRegion == "" || numberRegion == "ZZ" {
			continue
		}
		candidate := Candidate{
			Source:     "phone",
			Name:       "Phone number " + formatted,
			Country:    numberRegion,
			Confidence: 0.40,
			Reasoning:  fmt.Sprintf("Number %s belongs to region %s", formatted, numberRegion),
		}
		if centroid, ok := countryCentroids[numberRegion]; ok {
			candidate.Name = fmt.Sprintf("%s (%s)", centroid.Name, formatted)
			candidate.Country = centroid.Name
			candidate.Lat = centroid.Lat
			candidate.Lng = centroid.Lng
			candidate.Confidence = 0.50
			candidate.RadiusMeters = 500000
			candidate.Reasoning += fmt.Sprintf("; centroid of %s is an approximate anchor", centroid.Name)
		}
		if geo, err := phonenumbers.GetGeocodingForNumber(number, "en"); err == nil && strings.TrimSpace(geo) != "" {
			candidate.Reasoning += "; the area code suggests " + strings.TrimSpace(geo)
			if candidate.RadiusMeters == 0 || candidate.RadiusMeters > 150000 {
				candidate.RadiusMeters = 150000
			}
		}
		out = append(out, candidate)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Confidence > out[j].Confidence })
	return out
}

// PhoneGeocodingHints returns the locations libphonenumber associates with
// the numbers in text (for example "San Francisco, CA"). They geocode far
// more precisely than a country centroid.
func PhoneGeocodingHints(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, raw := range phoneLikeRe.FindAllString(text, -1) {
		normalized := normalizePhone(raw)
		if normalized == "" {
			continue
		}
		number, err := phonenumbers.Parse(normalized, "ZZ")
		if err != nil || !phonenumbers.IsValidNumber(number) {
			continue
		}
		geo, err := phonenumbers.GetGeocodingForNumber(number, "en")
		if err != nil {
			continue
		}
		geo = strings.TrimSpace(geo)
		if geo == "" || seen[geo] {
			continue
		}
		seen[geo] = true
		out = append(out, geo)
		if len(out) >= 3 {
			break
		}
	}
	return out
}

func normalizePhone(raw string) string {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimRight(raw, " .-/")
	var b strings.Builder
	for i, r := range raw {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '+' && i == 0:
			b.WriteRune(r)
		}
	}
	out := b.String()
	if strings.HasPrefix(out, "00") {
		out = "+" + out[2:]
	}
	digits := strings.TrimPrefix(out, "+")
	if len(digits) < 7 || len(digits) > 15 {
		return ""
	}
	return out
}
