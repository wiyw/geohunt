package solvers

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// scriptRules maps writing systems to the countries where they are common.
var scriptRules = []struct {
	name      string
	table     *unicode.RangeTable
	countries []string
}{
	{"Han", unicode.Han, []string{"CN", "TW"}},
	{"Hiragana", unicode.Hiragana, []string{"JP"}},
	{"Katakana", unicode.Katakana, []string{"JP"}},
	{"Hangul", unicode.Hangul, []string{"KR"}},
	{"Cyrillic", unicode.Cyrillic, []string{"RU", "UA", "BG", "RS"}},
	{"Arabic", unicode.Arabic, []string{"EG", "SA", "MA", "AE"}},
	{"Thai", unicode.Thai, []string{"TH"}},
	{"Devanagari", unicode.Devanagari, []string{"IN", "NP"}},
	{"Hebrew", unicode.Hebrew, []string{"IL"}},
	{"Greek", unicode.Greek, []string{"GR"}},
	{"Bengali", unicode.Bengali, []string{"BD", "IN"}},
	{"Tamil", unicode.Tamil, []string{"IN", "LK"}},
	{"Telugu", unicode.Telugu, []string{"IN"}},
	{"Kannada", unicode.Kannada, []string{"IN"}},
	{"Malayalam", unicode.Malayalam, []string{"IN"}},
	{"Gujarati", unicode.Gujarati, []string{"IN"}},
	{"Gurmukhi", unicode.Gurmukhi, []string{"IN"}},
	{"Ethiopic", unicode.Ethiopic, []string{"ET"}},
	{"Georgian", unicode.Georgian, []string{"GE"}},
	{"Armenian", unicode.Armenian, []string{"AM"}},
	{"Khmer", unicode.Khmer, []string{"KH"}},
	{"Lao", unicode.Lao, []string{"LA"}},
	{"Myanmar", unicode.Myanmar, []string{"MM"}},
	{"Sinhala", unicode.Sinhala, []string{"LK"}},
}

var strongScripts = map[string]bool{
	"Hiragana": true, "Katakana": true, "Hangul": true, "Thai": true,
	"Hebrew": true, "Greek": true, "Georgian": true, "Armenian": true,
	"Khmer": true, "Lao": true, "Myanmar": true, "Sinhala": true,
	"Ethiopic": true,
}

var tldCountry = map[string]string{
	"de": "DE", "fr": "FR", "uk": "GB", "jp": "JP", "ru": "RU", "br": "BR",
	"in": "IN", "au": "AU", "ca": "CA", "us": "US", "it": "IT", "es": "ES",
	"nl": "NL", "se": "SE", "no": "NO", "fi": "FI", "pl": "PL", "cz": "CZ",
	"at": "AT", "ch": "CH", "be": "BE", "pt": "PT", "gr": "GR", "tr": "TR",
	"mx": "MX", "ar": "AR", "cl": "CL", "za": "ZA", "kr": "KR", "cn": "CN",
	"tw": "TW", "hk": "HK", "sg": "SG", "th": "TH", "vn": "VN", "id": "ID",
	"ph": "PH", "my": "MY", "nz": "NZ", "ie": "IE", "dk": "DK", "hu": "HU",
	"ro": "RO", "sk": "SK", "si": "SI", "hr": "HR", "rs": "RS", "bg": "BG",
	"ua": "UA", "il": "IL", "ae": "AE", "sa": "SA", "eg": "EG", "ma": "MA",
	"ng": "NG", "ke": "KE", "pe": "PE", "uy": "UY", "co": "CO", "is": "IS",
	"lt": "LT", "lv": "LV", "ee": "EE", "lu": "LU", "np": "NP", "bd": "BD",
	"lk": "LK", "kh": "KH", "la": "LA", "mm": "MM", "et": "ET", "ge": "GE",
	"am": "AM", "az": "AZ", "kz": "KZ", "mn": "MN",
}

var currencyCountries = map[string][]string{
	"£":  {"GB"},
	"₹":  {"IN"},
	"₩":  {"KR"},
	"₽":  {"RU"},
	"₺":  {"TR"},
	"฿":  {"TH"},
	"₴":  {"UA"},
	"₪":  {"IL"},
	"₫":  {"VN"},
	"₱":  {"PH"},
	"₦":  {"NG"},
	"₸":  {"KZ"},
	"₮":  {"MN"},
	"₾":  {"GE"},
	"₼":  {"AZ"},
	"R$": {"BR"},
	"€":  {"EU"},
	"¥":  {"JP", "CN"},
}

var domainRe = regexp.MustCompile(`(?i)\b(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,24}\b`)

// leftDriving holds the countries that drive on the left.
var leftDriving = map[string]bool{
	"GB": true, "IE": true, "JP": true, "AU": true, "NZ": true, "IN": true,
	"PK": true, "BD": true, "LK": true, "NP": true, "BT": true, "TH": true,
	"ID": true, "MY": true, "SG": true, "BN": true, "HK": true, "MO": true,
	"ZA": true, "KE": true, "TZ": true, "UG": true, "ZM": true, "ZW": true,
	"BW": true, "LS": true, "SZ": true, "MW": true, "MZ": true, "MU": true,
	"CY": true, "MT": true, "GY": true, "SR": true, "JM": true, "TT": true,
	"BS": true, "BB": true, "FJ": true, "PG": true, "SB": true, "WS": true,
	"TO": true, "NR": true, "KI": true, "TV": true, "GD": true, "DM": true,
	"LC": true, "VC": true, "KN": true, "AG": true, "MV": true,
}

// DrivingSide reports "left" or "right" for a known country code.
func DrivingSide(code string) (string, bool) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" {
		return "", false
	}
	if leftDriving[code] {
		return "left", true
	}
	if _, known := countryCentroids[code]; known {
		return "right", true
	}
	return "", false
}

var placeKeywordRe = regexp.MustCompile(`(?i)\b(street|road|avenue|boulevard|square|plaza|park|station|airport|hotel|museum|church|cathedral|temple|mosque|market|bridge|tower|castle|palace|theatre|theater|cinema|bank|hospital|university|school|library|mall|centre|center|harbour|harbor|marina|beach|lighthouse|monument|memorial|garden|zoo|stadium)\b`)

// OCRPlaceQueries turns sign-like OCR lines (those carrying a place keyword)
// into geocoder queries, combined with the scene's city and country.
func OCRPlaceQueries(ocrText, city, country string) []string {
	var out []string
	for _, line := range strings.Split(ocrText, "\n") {
		line = strings.TrimSpace(line)
		if len(line) < 4 || len(line) > 70 || strings.HasPrefix(line, "---") {
			continue
		}
		if !placeKeywordRe.MatchString(line) {
			continue
		}
		cleaned := strings.Join(strings.Fields(line), " ")
		if city != "" {
			out = append(out, cleaned+", "+city)
		}
		if country != "" {
			out = append(out, cleaned+", "+country)
		}
		out = append(out, cleaned)
		if len(out) >= 8 {
			break
		}
	}
	return out
}

var ocrNoiseWords = map[string]bool{
	"open": true, "closed": true, "exit": true, "entrance": true, "push": true,
	"pull": true, "stop": true, "sale": true, "danger": true, "warning": true,
	"parking": true, "private": true, "public": true, "welcome": true,
	"hours": true, "today": true, "phone": true, "email": true, "www": true,
}

// OCRLooseQueries is the fallback when no vision model is available: it keeps
// plausible multi-word OCR lines even without a place keyword, since a sign
// like "LA TOUR EIFFEL" is still geocodable.
func OCRLooseQueries(ocrText, city, country string) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(ocrText, "\n") {
		line = strings.TrimSpace(line)
		if len(line) < 6 || len(line) > 60 || strings.HasPrefix(line, "---") {
			continue
		}
		words := strings.Fields(line)
		if len(words) < 2 || len(words) > 6 {
			continue
		}
		letters, others := 0, 0
		for _, r := range line {
			switch {
			case unicode.IsLetter(r) || r == ' ':
				letters++
			case unicode.IsDigit(r):
			default:
				others++
			}
		}
		if letters < len([]rune(line))*3/4 || others > 3 {
			continue
		}
		if ocrNoiseWords[strings.ToLower(words[0])] {
			continue
		}
		cleaned := strings.Join(words, " ")
		if seen[cleaned] {
			continue
		}
		seen[cleaned] = true
		if city != "" {
			out = append(out, cleaned+", "+city)
		}
		if country != "" {
			out = append(out, cleaned+", "+country)
		}
		out = append(out, cleaned)
		if len(out) >= 6 {
			break
		}
	}
	return out
}

// TextClueCandidates derives country-level hints from visible text entirely
// offline: writing systems, country-code TLDs, currency symbols and country
// names. They anchor the Overpass search when no GPS is available.
func TextClueCandidates(text string) []Candidate {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	lower := strings.ToLower(text)
	best := map[string]Candidate{}

	consider := func(code string, confidence float64, reason string) {
		centroid, ok := countryCentroids[code]
		if !ok {
			return
		}
		if existing, seen := best[code]; seen && existing.Confidence >= confidence {
			return
		}
		best[code] = Candidate{
			Source:       "text",
			Name:         centroid.Name,
			Country:      centroid.Name,
			Lat:          centroid.Lat,
			Lng:          centroid.Lng,
			Confidence:   confidence,
			RadiusMeters: 500000,
			Reasoning:    reason,
		}
	}

	counts := map[string]int{}
	totalLetters := 0
	for _, r := range text {
		for _, rule := range scriptRules {
			if unicode.Is(rule.table, r) {
				counts[rule.name]++
				totalLetters++
				break
			}
		}
	}
	kana := counts["Hiragana"] + counts["Katakana"]
	for _, rule := range scriptRules {
		n := counts[rule.name]
		minimum := 3
		if rule.name == "Hiragana" || rule.name == "Katakana" {
			minimum = 1
		}
		if n < minimum {
			continue
		}
		if rule.name == "Han" && kana > 0 {
			continue // Japanese uses Han too; the kana rule is the better hint
		}
		fraction := 0.0
		if totalLetters > 0 {
			fraction = float64(n) / float64(totalLetters)
		}
		base := 0.30 + 0.18*math.Min(1, fraction*2)
		if strongScripts[rule.name] && base < 0.46 {
			// Kana, Hangul, Thai and friends are almost unique to one country.
			base = 0.46
		}
		for i, code := range rule.countries {
			consider(code, base-0.04*float64(i),
				fmt.Sprintf("%s script detected (%d characters)", rule.name, n))
		}
	}

	for _, domain := range domainRe.FindAllString(lower, -1) {
		labels := strings.Split(domain, ".")
		if len(labels) < 2 {
			continue
		}
		if code, ok := tldCountry[labels[len(labels)-1]]; ok {
			consider(code, 0.46, "country-code domain "+domain)
		}
	}

	for symbol, codes := range currencyCountries {
		if !strings.Contains(text, symbol) {
			continue
		}
		for i, code := range codes {
			consider(code, 0.38-0.04*float64(i), "currency symbol "+symbol)
		}
	}

	for code, centroid := range countryCentroids {
		if code == "EU" || len(centroid.Name) < 4 {
			continue
		}
		if mentionsWord(lower, strings.ToLower(centroid.Name)) {
			consider(code, 0.42, "country name mentioned: "+centroid.Name)
		}
	}

	out := make([]Candidate, 0, len(best))
	for _, candidate := range best {
		out = append(out, candidate)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Confidence > out[j].Confidence })
	if len(out) > 12 {
		out = out[:12]
	}
	return out
}

func mentionsWord(haystack, needle string) bool {
	index := strings.Index(haystack, needle)
	for index >= 0 {
		end := index + len(needle)
		beforeOK := index == 0 || !isWordByte(haystack[index-1])
		afterOK := end >= len(haystack) || !isWordByte(haystack[end])
		if beforeOK && afterOK {
			return true
		}
		next := strings.Index(haystack[index+1:], needle)
		if next < 0 {
			return false
		}
		index = index + 1 + next
	}
	return false
}

func isWordByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b >= 0x80
}
