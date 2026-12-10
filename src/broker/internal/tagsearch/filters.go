package tagsearch

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/catalogsearch"
)

// Filters are the fora-music-v1 search filters of a request: required
// constraints on the tracks a search may return. The zero value has no filter.
type Filters struct {
	// AnyOf holds one tag set per filter key. A track must have at least one
	// tag of every set: OR within a key, AND across keys.
	AnyOf [][]string
	// Languages are lower-case BCP 47 tags; a track matches one when its tag
	// equals it or continues it after a hyphen. Nil is no language filter.
	Languages   []string
	MinBPM      *int
	MaxBPM      *int
	MinDuration *float64
	MaxDuration *float64
	// ReleaseFrom and ReleaseTo bound the release date's period, as
	// YYYY-MM-DD, inclusive. Nil is unbounded.
	ReleaseFrom *string
	ReleaseTo   *string
}

// Empty reports whether f constrains nothing.
func (f Filters) Empty() bool {
	return len(f.AnyOf) == 0 && f.Languages == nil && f.MinBPM == nil && f.MaxBPM == nil &&
		f.MinDuration == nil && f.MaxDuration == nil && f.ReleaseFrom == nil && f.ReleaseTo == nil
}

// labelKeys maps each label filter key to the facet it constrains.
var labelKeys = map[string]string{
	"music.genre":        facetGenre,
	"music.mood":         facetMood,
	"music.instruments":  facetInstrument,
	"music.suitable_for": facetUse,
	"music.energy":       facetEnergy,
	"music.subgenres":    facetSubgenre,
	"music.themes":       facetTheme,
}

// booleanKeys maps each boolean filter key to the facet it constrains.
var booleanKeys = map[string]string{
	"music.vocals":      facetVocals,
	"music.contains_ai": facetContainsAI,
}

// ParseFilters reads the fora-music-v1 keys of a search_filters object, as
// decoded from JSON. Keys the profile does not define are ignored. A defined
// key with a malformed value is a *catalogsearch.FilterError, and its Reason
// may quote the value. Values are not checked against the catalog: a
// well-formed value no track has matches nothing.
func ParseFilters(raw map[string]any) (Filters, error) {
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys) // the first malformed key reported does not depend on map order
	var f Filters
	for _, key := range keys {
		if err := f.add(key, raw[key]); err != nil {
			return Filters{}, &catalogsearch.FilterError{Key: key, Reason: err.Error()}
		}
	}
	return f, nil
}

func (f *Filters) add(key string, v any) error {
	var err error
	var tags []string
	switch key {
	case "music.bpm_range":
		f.MinBPM, f.MaxBPM, err = parseRange(v, parseBPM)
	case "music.duration_seconds_range":
		f.MinDuration, f.MaxDuration, err = parseRange(v, parseSeconds)
	case "music.release_date_range":
		f.ReleaseFrom, f.ReleaseTo, err = parseDateRange(v)
	case "music.language":
		f.Languages, err = languageTags(v)
	case "music.label":
		tags, err = labelNameTags(v)
	default:
		tags, err = facetTags(key, v)
	}
	if len(tags) > 0 {
		f.AnyOf = append(f.AnyOf, tags)
	}
	return err
}

// facetTags reads the value of an identifier, boolean or label key as the
// tags a track must have one of. A key the profile does not define gives no
// tag and no error.
func facetTags(key string, v any) ([]string, error) {
	if id, ok := identifierKeys[key]; ok {
		return identifierTags(id, v)
	}
	if facet, ok := booleanKeys[key]; ok {
		b, ok := v.(bool)
		if !ok {
			return nil, errors.New("must be a boolean")
		}
		return []string{facet + ":" + strconv.FormatBool(b)}, nil
	}
	if facet, ok := labelKeys[key]; ok {
		return labelTags(facet, v)
	}
	return nil, nil
}

// labelTags reads a label or a non-empty array of labels as facet tags.
func labelTags(facet string, v any) ([]string, error) {
	values, err := oneOrMany(v, "a label or an array of labels")
	if err != nil {
		return nil, err
	}
	tags := make([]string, 0, len(values))
	for _, e := range values {
		s, ok := e.(string)
		if !ok || !validLabel(s) {
			return nil, fmt.Errorf("%v is not a label: non-empty, trimmed, with no upper- or title-case letter", e)
		}
		if facet == facetEnergy && !validEnergy(s) {
			return nil, fmt.Errorf("%q is not low, medium or high", s)
		}
		tags = append(tags, facet+":"+s)
	}
	return tags, nil
}

// identifierTags reads one identifier or a non-empty array of them as
// exact-match tags.
func identifierTags(id identifier, v any) ([]string, error) {
	return stringTags(v, func(s string) (string, error) {
		if !id.pattern.MatchString(s) {
			return "", fmt.Errorf("%q is not %s", s, id.what)
		}
		return id.facet + ":" + s, nil
	})
}

// labelNameTags reads a record label name or a non-empty array of them. The
// match is case-insensitive, so the tags are lower case.
func labelNameTags(v any) ([]string, error) {
	return stringTags(v, func(s string) (string, error) {
		if s == "" {
			return "", errors.New("a record label name must not be empty")
		}
		return facetLabel + ":" + strings.ToLower(s), nil
	})
}

// languageTags reads a BCP 47 tag or a non-empty array of them, in lower case.
func languageTags(v any) ([]string, error) {
	return stringTags(v, func(s string) (string, error) {
		if !languagePattern.MatchString(s) {
			return "", fmt.Errorf("%q is not a BCP 47 tag", s)
		}
		return strings.ToLower(s), nil
	})
}

// stringTags reads a string or a non-empty array of strings, each turned into
// a tag by tag.
func stringTags(v any, tag func(string) (string, error)) ([]string, error) {
	values, err := oneOrMany(v, "a string or an array of strings")
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(values))
	for _, e := range values {
		s, ok := e.(string)
		if !ok {
			return nil, fmt.Errorf("%v is not a string", e)
		}
		t, err := tag(s)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// parseDateRange reads "START/END", "START/" or "/END", each date YYYY,
// YYYY-MM or YYYY-MM-DD, into the first day of START and the last day of END.
func parseDateRange(v any) (from, to *string, err error) {
	s, ok := v.(string)
	if !ok {
		return nil, nil, errors.New("must be a string START/END, START/ or /END")
	}
	start, end, found := strings.Cut(s, "/")
	if !found || (start == "" && end == "") {
		return nil, nil, fmt.Errorf("%q is not START/END, START/ or /END; the separator is /", s)
	}
	if start != "" {
		first, _, ok := period(start)
		if !ok {
			return nil, nil, fmt.Errorf("%q in %q is not a date YYYY, YYYY-MM or YYYY-MM-DD", start, s)
		}
		from = &first
	}
	if end != "" {
		_, last, ok := period(end)
		if !ok {
			return nil, nil, fmt.Errorf("%q in %q is not a date YYYY, YYYY-MM or YYYY-MM-DD", end, s)
		}
		to = &last
	}
	if from != nil && to != nil && *from > *to {
		return nil, nil, fmt.Errorf("%q has START after END", s)
	}
	return from, to, nil
}

// oneOrMany reads a filter value that is one string or a non-empty array. It
// returns the values unchecked; the caller checks each one.
func oneOrMany(v any, what string) ([]any, error) {
	switch x := v.(type) {
	case string:
		return []any{x}, nil
	case []any:
		if len(x) == 0 {
			return nil, errors.New("must not be an empty array")
		}
		return x, nil
	default:
		return nil, errors.New("must be " + what)
	}
}

// parseRange reads "MIN-MAX", "MIN-" or "-MAX" into inclusive bounds.
func parseRange[T int | float64](v any, parse func(string) (T, bool)) (lo, hi *T, err error) {
	s, ok := v.(string)
	if !ok {
		return nil, nil, errors.New("must be a string MIN-MAX, MIN- or -MAX")
	}
	los, his, found := strings.Cut(s, "-")
	if !found || (los == "" && his == "") {
		return nil, nil, fmt.Errorf("%q is not MIN-MAX, MIN- or -MAX", s)
	}
	for _, b := range []struct {
		text string
		dst  **T
	}{{los, &lo}, {his, &hi}} {
		if b.text == "" {
			continue
		}
		n, ok := parse(b.text)
		if !ok {
			return nil, nil, fmt.Errorf("%q in %q is not a positive number of the right kind", b.text, s)
		}
		*b.dst = &n
	}
	if lo != nil && hi != nil && *lo > *hi {
		return nil, nil, fmt.Errorf("%q has MIN greater than MAX", s)
	}
	return lo, hi, nil
}

func parseBPM(s string) (int, bool) {
	n, err := strconv.Atoi(s)
	return n, err == nil && n > 0
}

func parseSeconds(s string) (float64, bool) {
	n, err := strconv.ParseFloat(s, 64)
	return n, err == nil && n > 0 && !math.IsInf(n, 0)
}

// validLabel reports whether s is a canonical label: non-empty, with no
// leading or trailing Unicode whitespace and no upper-case or title-case
// letter. The fora-music-v1 schema's Label pattern states the same rule with
// the classes [\t-\r\u0085\p{Z}] (exactly unicode.IsSpace) and \p{Lu}\p{Lt}
// (unicode.IsUpper, unicode.IsTitle), so a label the schema accepts loads.
func validLabel(s string) bool {
	return s != "" && strings.TrimSpace(s) == s &&
		!strings.ContainsFunc(s, func(r rune) bool { return unicode.IsUpper(r) || unicode.IsTitle(r) })
}

func validEnergy(s string) bool {
	return s == "low" || s == "medium" || s == "high"
}
