package guide

import (
	"regexp"
	"strings"

	"github.com/FizzyGalacticus/bunnycast/internal/sources"
)

var (
	// targetCallRE finds a US broadcast call sign in a channel name, as in
	// "KVVU FOX 5 Las Vegas" or "Fox 5 KVVU". Upper case only, so ordinary
	// words ("Kids", "Wild") never count.
	targetCallRE = regexp.MustCompile(`\b([KW][A-Z]{3})\b`)
	// guideCallRE matches a guide channel named for a station's main feed:
	// "KVVU", "KVVU-DT" or "KVVU-TV", but not a subchannel like "KVVU-DT2".
	guideCallRE = regexp.MustCompile(`(?i)^([KW][A-Z]{3})(?:[- ](?:DT|TV|HD|CD|LD|LP))?$`)
)

const callPrefix = "call:"

// targetKeys are the keys a target is matched by: its normalized name and,
// for a US station, its call sign.
func targetKeys(t Target) []string {
	var keys []string
	if key := sources.NormalizeName(t.Name); key != "" {
		keys = append(keys, key)
	}
	if t.Country == "" || strings.EqualFold(t.Country, "US") {
		if m := targetCallRE.FindStringSubmatch(t.Name); m != nil {
			keys = append(keys, callPrefix+strings.ToLower(m[1]))
		}
	}
	return keys
}

// guideKeys are the keys a guide channel's display name answers to.
func guideKeys(display string) []string {
	var keys []string
	if key := sources.NormalizeName(display); key != "" {
		keys = append(keys, key)
	}
	if m := guideCallRE.FindStringSubmatch(strings.TrimSpace(display)); m != nil {
		keys = append(keys, callPrefix+strings.ToLower(m[1]))
	}
	return keys
}
