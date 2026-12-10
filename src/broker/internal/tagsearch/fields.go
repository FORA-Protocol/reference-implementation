package tagsearch

import (
	"regexp"
	"strings"
	"time"
)

// The fora-music-v1 formats the Broker checks, in the feed and in the filters.
// Each pattern is the schema's own; label_schema_test.go holds them to it.
var (
	isrcPattern     = regexp.MustCompile(`^[A-Z]{2}[A-Z0-9]{3}[0-9]{7}$`)
	upcPattern      = regexp.MustCompile(`^[0-9]{12,14}$`)
	gridPattern     = regexp.MustCompile(`^A1[A-Z0-9]{5}[A-Z0-9]{10}[A-Z0-9]$`)
	iswcPattern     = regexp.MustCompile(`^T[0-9]{10}$`)
	warningPattern  = regexp.MustCompile(`^(?:explicit|explicit_edited|not_explicit)$`)
	languagePattern = regexp.MustCompile(
		`^(?:(?:en-GB-oed|i-ami|i-bnn|i-default|i-enochian|i-hak|i-klingon|i-lux|i-mingo|i-navajo|i-pwn|` +
			`i-tao|i-tay|i-tsu|sgn-BE-FR|sgn-BE-NL|sgn-CH-DE|art-lojban|cel-gaulish|no-bok|no-nyn|zh-guoyu|` +
			`zh-hakka|zh-min|zh-min-nan|zh-xiang)|` +
			`(?:(?:[A-Za-z]{2,3}(?:-[A-Za-z]{3}){0,3}|[A-Za-z]{4,8})(?:-[A-Za-z]{4})?(?:-(?:[A-Za-z]{2}|[0-9]{3}))?` +
			`(?:-(?:[A-Za-z0-9]{5,8}|[0-9][A-Za-z0-9]{3}))*(?:-[0-9A-WY-Za-wy-z](?:-[A-Za-z0-9]{2,8})+)*` +
			`(?:-[Xx](?:-[A-Za-z0-9]{1,8})+)?)|[Xx](?:-[A-Za-z0-9]{1,8})+)$`,
	)
)

// identifier is a field matched exactly, and only by its search filter: its
// tags stay out of the vocabulary, so the query model never sees them.
type identifier struct {
	facet, what string
	pattern     *regexp.Regexp
}

// identifierKeys maps each exact-match filter key to its identifier.
var identifierKeys = map[string]identifier{
	"music.isrc":             {facetISRC, "a 12-character upper-case ISRC without hyphens", isrcPattern},
	"music.upc":              {facetUPC, "a UPC or EAN of 12 to 14 digits", upcPattern},
	"music.grid":             {facetGRid, "an 18-character GRid without hyphens", gridPattern},
	"music.iswc":             {facetISWC, "an ISWC: T and 10 digits", iswcPattern},
	"music.parental_warning": {facetWarning, "explicit, explicit_edited or not_explicit", warningPattern},
}

// dayLayout is the form of a day: strings in it compare in date order.
const dayLayout = "2006-01-02"

// period returns the first and the last day of a YYYY, YYYY-MM or YYYY-MM-DD
// date. A date with fewer parts covers its whole year or month.
func period(s string) (first, last string, ok bool) {
	for _, p := range []struct {
		layout string
		years  int
		months int
		days   int
	}{{"2006", 1, 0, 0}, {"2006-01", 0, 1, 0}, {dayLayout, 0, 0, 1}} {
		if len(s) != len(p.layout) {
			continue
		}
		t, err := time.Parse(p.layout, s)
		if err != nil {
			return "", "", false
		}
		return t.Format(dayLayout), t.AddDate(p.years, p.months, p.days-1).Format(dayLayout), true
	}
	return "", "", false
}

// languageMatches reports whether the track's language tag equals the filter's
// tag or continues it after a hyphen. Both are lower case.
func languageMatches(track, filter string) bool {
	return track == filter || strings.HasPrefix(track, filter+"-")
}
