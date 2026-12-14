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
	Total int `json:"total"`
	// Adult is how many channels are adult content, counted whether or
	// not they are included in the other facets.
	Adult      int     `json:"adult"`
	Sources    []Facet `json:"sources"`
	Providers  []Facet `json:"providers"`
	Countries  []Facet `json:"countries"`
	Languages  []Facet `json:"languages"`
	Qualities  []Facet `json:"qualities"`
	Categories []Facet `json:"categories"`
	Statuses   []Facet `json:"statuses"`
}

// Facets counts the channels of enabled sources by each filterable field,
// with or without adult channels. Results are cached until the channels
// change.
func (s *Store) Facets(ctx context.Context, includeAdult bool) (*Facets, error) {
	gen := s.gen.Load()
	s.facetM.Lock()
	defer s.facetM.Unlock()
	if s.facets == nil || s.facetG != gen {
		safe, all, err := s.countFacets(ctx)
		if err != nil {
			return nil, err
		}
		s.facets, s.facetsAll, s.facetG = safe, all, gen
	}
	if includeAdult {
		return s.facetsAll, nil
	}
	return s.facets, nil
}

// countFacets counts both facet sets in one pass: without and with adult
// channels.
func (s *Store) countFacets(ctx context.Context) (safe, all *Facets, err error) {
	rows, err := s.ro.QueryContext(ctx, `SELECT c.source_id, s.name, s.provider, c.country, c.country_text,
		c.languages, c.language_names, `+bucketSQL+`, c.categories, c.status, `+adultSQL+`
		`+channelFrom+` WHERE s.enabled = 1`)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()

	safeSet, allSet := newFacetSet(), newFacetSet()
	adult := 0
	for rows.Next() {
		var r facetRow
		var isAdult bool
		if err := rows.Scan(&r.sourceID, &r.sourceName, &r.provider, &r.country, &r.countryText, &r.languages,
			&r.languageNames, &r.bucket, &r.categories, &r.status, &isAdult); err != nil {
			return nil, nil, err
		}
		allSet.add(r)
		if isAdult {
			adult++
			continue
		}
		safeSet.add(r)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	safe, all = safeSet.facets(), allSet.facets()
	safe.Adult, all.Adult = adult, adult
	return safe, all, nil
}

type facetRow struct {
	sourceID, sourceName, provider, country, countryText string
	languages, languageNames, bucket, categories, status string
}

// facetSet accumulates counts for every filter.
type facetSet struct {
	total  int
	counts map[string]*counter
}

func newFacetSet() *facetSet {
	return &facetSet{counts: map[string]*counter{}}
}

func (f *facetSet) get(name string) *counter {
	if f.counts[name] == nil {
		f.counts[name] = &counter{index: map[string]int{}}
	}
	return f.counts[name]
}

func (f *facetSet) add(r facetRow) {
	f.total++
	f.get("sources").add(r.sourceID, r.sourceName, r.provider)
	f.get("providers").add(r.provider, r.provider, "")
	f.get("countries").add(orNone(r.country), strings.TrimSpace(strings.TrimPrefix(r.countryText, r.country)), "")
	f.get("qualities").add(r.bucket, r.bucket, "")
	f.get("statuses").add(orValue(r.status, StatusUnknown), orValue(r.status, StatusUnknown), "")
	addList(f.get("languages"), r.languages, r.languageNames, LanguageNone)
	addList(f.get("categories"), r.categories, r.categories, CategoryNone)
}

func (f *facetSet) facets() *Facets {
	return &Facets{
		Total:      f.total,
		Sources:    f.get("sources").sorted(byGroupThenLabel),
		Providers:  f.get("providers").sorted(byLabel),
		Countries:  f.get("countries").sorted(byLabel),
		Languages:  f.get("languages").sorted(byCount),
		Qualities:  f.get("qualities").sorted(byOrder("4K", "1080p", "720p", "SD", "Unknown")),
		Categories: f.get("categories").sorted(byLabel),
		Statuses:   f.get("statuses").sorted(byOrder(StatusOnline, StatusOffline, StatusUnknown)),
	}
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
