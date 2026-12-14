package catalog

import (
	"cmp"
	"context"
	"slices"
	"strings"
)

// Facet is one filter value with the number of channels that have it.
type Facet struct {
	Value string `json:"value"`
	Label string `json:"label"`
	Group string `json:"group,omitempty"`
	Count int    `json:"count"`
}

// Facets lists the values each filter can take.
type Facets struct {
	Total      int     `json:"total"`
	Sources    []Facet `json:"sources"`
	Providers  []Facet `json:"providers"`
	Countries  []Facet `json:"countries"`
	Languages  []Facet `json:"languages"`
	Qualities  []Facet `json:"qualities"`
	Categories []Facet `json:"categories"`
	Statuses   []Facet `json:"statuses"`
}

// Facets counts the channels of enabled sources by each filterable field.
// The result is cached until the channels change.
func (s *Store) Facets(ctx context.Context) (*Facets, error) {
	gen := s.gen.Load()
	s.facetM.Lock()
	defer s.facetM.Unlock()
	if s.facets != nil && s.facetG == gen {
		return s.facets, nil
	}

	rows, err := s.ro.QueryContext(ctx, `SELECT c.source_id, s.name, s.provider, c.country, c.country_text,
		c.languages, c.language_names, `+bucketSQL+`, c.categories, c.status
		`+channelFrom+` WHERE s.enabled = 1 AND c.nsfw = 0`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	counts := map[string]*counter{}
	get := func(name string) *counter {
		if counts[name] == nil {
			counts[name] = &counter{index: map[string]int{}}
		}
		return counts[name]
	}
	total := 0
	for rows.Next() {
		var sourceID, sourceName, provider, country, countryText, languages, languageNames, bucket, categories, status string
		if err := rows.Scan(&sourceID, &sourceName, &provider, &country, &countryText, &languages,
			&languageNames, &bucket, &categories, &status); err != nil {
			return nil, err
		}
		total++
		get("sources").add(sourceID, sourceName, provider)
		get("providers").add(provider, provider, "")
		get("countries").add(orNone(country), strings.TrimSpace(strings.TrimPrefix(countryText, country)), "")
		get("qualities").add(bucket, bucket, "")
		get("statuses").add(orValue(status, StatusUnknown), orValue(status, StatusUnknown), "")
		addList(get("languages"), languages, languageNames, LanguageNone)
		addList(get("categories"), categories, categories, CategoryNone)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	f := &Facets{
		Total:      total,
		Sources:    get("sources").sorted(byGroupThenLabel),
		Providers:  get("providers").sorted(byLabel),
		Countries:  get("countries").sorted(byLabel),
		Languages:  get("languages").sorted(byCount),
		Qualities:  get("qualities").sorted(byOrder("4K", "1080p", "720p", "SD", "Unknown")),
		Categories: get("categories").sorted(byLabel),
		Statuses:   get("statuses").sorted(byOrder(StatusOnline, StatusOffline, StatusUnknown)),
	}
	s.facets, s.facetG = f, gen
	return f, nil
}

type counter struct {
	facets []Facet
	index  map[string]int
}

func (c *counter) add(value, label, group string) {
	if i, ok := c.index[value]; ok {
		c.facets[i].Count++
		return
	}
	if label == "" {
		label = value
	}
	c.index[value] = len(c.facets)
	c.facets = append(c.facets, Facet{Value: value, Label: label, Group: group, Count: 1})
}

func addList(c *counter, values, labels, none string) {
	if values == "" {
		c.add(none, "Unknown", "")
		return
	}
	vs, ls := strings.Split(values, ","), strings.Split(labels, ",")
	for i, v := range vs {
		label := v
		if i < len(ls) && len(ls) == len(vs) {
			label = ls[i]
		}
		c.add(v, label, "")
	}
}

func (c *counter) sorted(less func(a, b Facet) int) []Facet {
	out := slices.Clone(c.facets)
	if out == nil {
		out = []Facet{}
	}
	slices.SortStableFunc(out, less)
	return out
}

func byLabel(a, b Facet) int {
	if a.Value == "none" || b.Value == "none" {
		// Unknown sorts last.
		return cmp.Compare(boolInt(a.Value == "none"), boolInt(b.Value == "none"))
	}
	return cmp.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label))
}

func byGroupThenLabel(a, b Facet) int {
	if c := cmp.Compare(strings.ToLower(a.Group), strings.ToLower(b.Group)); c != 0 {
		return c
	}
	return byLabel(a, b)
}

func byCount(a, b Facet) int {
	if c := cmp.Compare(b.Count, a.Count); c != 0 {
		return c
	}
	return byLabel(a, b)
}

func byOrder(order ...string) func(a, b Facet) int {
	return func(a, b Facet) int {
		return cmp.Compare(slices.Index(order, a.Value), slices.Index(order, b.Value))
	}
}

func orNone(s string) string {
	return orValue(s, "none")
}

func orValue(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
