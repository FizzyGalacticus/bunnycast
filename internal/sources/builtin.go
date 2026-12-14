// Package sources knows the free IPTV playlists the catalog is built from,
// downloads them, and turns their entries into catalog channels enriched
// with iptv-org's metadata (country, languages, categories, guides).
package sources

import (
	"strings"

	"github.com/FizzyGalacticus/bunnycast/internal/catalog"
)

// DefaultIPTVOrgAPI is the iptv-org database, used both as a source of
// streams and to enrich every other source's channels.
const DefaultIPTVOrgAPI = "https://iptv-org.github.io/api"

const (
	buddyBase   = "https://raw.githubusercontent.com/BuddyChewChew/app-m3u-generator/main/playlists/"
	apsattvBase = "https://www.apsattv.com/"
)

// region is one regional variant of a FAST service.
type region struct {
	code    string // playlist suffix, lower case
	country string // ISO 3166-1 alpha-2
	name    string
}

var (
	plutoRegions = []region{
		{"us", "US", "United States"}, {"ca", "CA", "Canada"}, {"gb", "GB", "United Kingdom"},
		{"de", "DE", "Germany"}, {"fr", "FR", "France"}, {"es", "ES", "Spain"}, {"it", "IT", "Italy"},
		{"mx", "MX", "Mexico"}, {"br", "BR", "Brazil"}, {"ar", "AR", "Argentina"}, {"cl", "CL", "Chile"},
		{"dk", "DK", "Denmark"}, {"no", "NO", "Norway"}, {"se", "SE", "Sweden"},
	}
	samsungRegions = []region{
		{"us", "US", "United States"}, {"ca", "CA", "Canada"}, {"gb", "GB", "United Kingdom"},
		{"de", "DE", "Germany"}, {"at", "AT", "Austria"}, {"ch", "CH", "Switzerland"}, {"fr", "FR", "France"},
		{"es", "ES", "Spain"}, {"it", "IT", "Italy"}, {"in", "IN", "India"}, {"kr", "KR", "South Korea"},
	}
	plexRegions = []region{
		{"us", "US", "United States"}, {"ca", "CA", "Canada"}, {"gb", "GB", "United Kingdom"},
		{"au", "AU", "Australia"}, {"nz", "NZ", "New Zealand"}, {"es", "ES", "Spain"}, {"fr", "FR", "France"},
		{"mx", "MX", "Mexico"},
	}
)

// Builtins returns the sources offered out of the box. Regional variants
// other than the US start disabled to keep the default catalog focused;
// every source can be toggled in the UI.
func Builtins() []catalog.Source {
	out := []catalog.Source{
		{
			ID: "iptv-org", Name: "iptv-org", Provider: "iptv-org", Kind: catalog.KindIPTVOrg,
			URL: DefaultIPTVOrgAPI, Enabled: true,
		},
		{
			ID: "free-tv", Name: "Free-TV", Provider: "Free-TV", Kind: catalog.KindM3U,
			URL: "https://raw.githubusercontent.com/Free-TV/IPTV/master/playlist.m3u8", Enabled: true,
		},
	}
	out = append(out, regional("pluto", "Pluto TV", "plutotv", plutoRegions)...)
	out = append(out, regional("samsung", "Samsung TV Plus", "samsungtvplus", samsungRegions)...)
	out = append(out, regional("plex", "Plex", "plex", plexRegions)...)
	out = append(out,
		catalog.Source{ID: "roku", Name: "The Roku Channel", Provider: "Roku", Kind: catalog.KindM3U,
			URL: buddyBase + "roku_all.m3u", Country: "US", Enabled: true},
		catalog.Source{ID: "tubi", Name: "Tubi", Provider: "Tubi", Kind: catalog.KindM3U,
			URL: buddyBase + "tubi_all.m3u", Country: "US", Enabled: true},
		apsattv("xumo", "Xumo Play", "US"),
		apsattv("localnow", "Local Now", "US"),
		apsattv("distro", "DistroTV", ""),
		apsattv("lg", "LG Channels", ""),
		apsattv("vizio", "Vizio WatchFree+", "US"),
		apsattv("tcl", "TCL tv+", "US"),
		apsattv("freelivesports", "FreeLiveSports", ""),
	)
	return out
}

func regional(idPrefix, provider, file string, regions []region) []catalog.Source {
	out := make([]catalog.Source, 0, len(regions))
	for _, r := range regions {
		out = append(out, catalog.Source{
			ID:       idPrefix + "-" + r.code,
			Name:     provider + " (" + r.name + ")",
			Provider: provider,
			Kind:     catalog.KindM3U,
			URL:      buddyBase + file + "_" + r.code + ".m3u",
			Country:  r.country,
			Enabled:  r.code == "us",
		})
	}
	return out
}

func apsattv(file, provider, country string) catalog.Source {
	return catalog.Source{
		ID:       strings.ReplaceAll(file, "_", "-"),
		Name:     provider,
		Provider: provider,
		Kind:     catalog.KindM3U,
		URL:      apsattvBase + file + ".m3u",
		Country:  country,
		Enabled:  true,
	}
}
