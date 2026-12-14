package sources

import (
	"crypto/sha1" //nolint:gosec // Used for stable short IDs, not security.
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var (
	resolutionRE = regexp.MustCompile(`(?i)\b(\d{3,4})([pi])\b`)
	// bracketRE matches iptv-org style suffixes such as "(1080p)" or
	// "[Geo-blocked]".
	bracketRE = regexp.MustCompile(`\s*[\(\[]([^\)\]]*)[\)\]]`)
	wordRE    = regexp.MustCompile(`(?i)\b(4k|uhd|fhd|hd|sd)\b`)
)

// knownLabels are bracketed name suffixes that describe the stream rather
// than name the channel.
var knownLabels = map[string]string{
	"geo-blocked": "Geo-blocked",
	"not 24/7":    "Not 24/7",
}

// circledLabels are the markers Free-TV appends to names.
var circledLabels = map[rune]string{
	'Ⓖ': "Geo-blocked",
	'Ⓨ': "YouTube",
}

// ParseQuality reads a quality hint such as "1080p", "576i", "4K" or "HD".
// It returns a label and the vertical resolution, or zero values.
func ParseQuality(s string) (string, int) {
	if m := resolutionRE.FindStringSubmatch(s); m != nil {
		h, _ := strconv.Atoi(m[1])
		if h >= 144 && h <= 4320 {
			return strconv.Itoa(h) + strings.ToLower(m[2]), h
		}
	}
	if m := wordRE.FindString(s); m != "" {
		switch strings.ToLower(m) {
		case "4k", "uhd":
			return "4K", 2160
		case "fhd":
			return "1080p", 1080
		case "hd":
			return "HD", 720
		case "sd":
			return "SD", 480
		}
	}
	return "", 0
}

// cleanTitle strips stream descriptors from a playlist title: resolution
// and status suffixes and Free-TV's circled markers. They come back as
// labels, plus any quality found.
func cleanTitle(title string) (name string, labels []string, quality string, height int) {
	var b strings.Builder
	for _, r := range title {
		if label, ok := circledLabels[r]; ok {
			labels = append(labels, label)
			continue
		}
		if r >= 'Ⓐ' && r <= 'ⓩ' {
			continue
		}
		b.WriteRune(r)
	}
	name = bracketRE.ReplaceAllStringFunc(b.String(), func(m string) string {
		inner := strings.TrimSpace(bracketRE.FindStringSubmatch(m)[1])
		if label, ok := knownLabels[strings.ToLower(inner)]; ok {
			labels = append(labels, label)
			return ""
		}
		if q, h := ParseQuality(inner); h > 0 && len(inner) <= 6 {
			quality, height = q, h
			return ""
		}
		return m
	})
	return strings.Join(strings.Fields(name), " "), labels, quality, height
}

// NormalizeName reduces a channel name to a key for fuzzy matching across
// sources: lower case letters and digits only, without quality words or
// bracketed notes.
func NormalizeName(s string) string {
	s = bracketRE.ReplaceAllString(s, " ")
	s = resolutionRE.ReplaceAllString(s, " ")
	s = wordRE.ReplaceAllString(s, " ")
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// channelID derives a stable ID for a channel within a source.
func channelID(sourceID string, parts ...string) string {
	h := sha1.New() //nolint:gosec // Stable IDs, not security.
	for _, p := range parts {
		h.Write([]byte(strings.ToLower(p)))
		h.Write([]byte{0})
	}
	return sourceID + "-" + hex.EncodeToString(h.Sum(nil))[:12]
}

// idAssigner hands out channel IDs, falling back to the URL to separate
// channels that share a tvg-id or name, and reports exact duplicates.
type idAssigner struct {
	sourceID string
	used     map[string]bool
}

func newIDAssigner(sourceID string) *idAssigner {
	return &idAssigner{sourceID: sourceID, used: map[string]bool{}}
}

// assign returns the channel's ID, or false when an identical entry was
// already seen.
func (a *idAssigner) assign(key, url string) (string, bool) {
	id := channelID(a.sourceID, key)
	if !a.used[id] {
		a.used[id] = true
		return id, true
	}
	id = channelID(a.sourceID, key, url)
	if a.used[id] {
		return "", false
	}
	a.used[id] = true
	return id, true
}

// splitAny splits on commas and semicolons, trimming and dropping blanks.
func splitAny(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == '|' }) {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}
