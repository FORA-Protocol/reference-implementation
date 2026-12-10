// Package tagsearch matches a structured tag extraction against an index of
// catalog resources built from the fora-music-v1 metadata of a catalog feed:
// the flat `music.<field>` keys of each record's `ext`.
//
// A tag is "facet:value", for example "mood:calm". The vocabulary is every tag
// present in the loaded feed except the identifier, record label and parental
// warning tags, which only search filters match, plus the fixed tempo, vocals
// and AI-content tags, so the index needs no separate vocabulary file. A
// missing metadata field is unknown, never a default: it contributes no include
// match and fails any exclusion, range or filter that constrains it.
package tagsearch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/FORA-Protocol/protocol/sdk/go/profiles/music"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/catalogfeed"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/configuredfile"
)

// Facet names. The `use` facet is read from the `suitable_for` field.
const (
	facetGenre      = "genre"
	facetMood       = "mood"
	facetInstrument = "instrument"
	facetEnergy     = "energy"
	facetVocals     = "vocals"
	facetUse        = "use"
	facetTempo      = "tempo"
	facetSubgenre   = "subgenre"
	facetTheme      = "theme"
	facetContainsAI = "contains_ai"
	// The facets below hold values only search filters match: their tags stay
	// out of the vocabulary, so the query model never sees or produces them.
	facetISRC    = "isrc"
	facetUPC     = "upc"
	facetGRid    = "grid"
	facetISWC    = "iswc"
	facetWarning = "parental_warning"
	// facetLabel holds the record label's name in lower case, so a filter on it
	// matches case-insensitively.
	facetLabel = "label"
)

// filterOnly are the facets kept out of the vocabulary.
var filterOnly = map[string]bool{
	facetISRC: true, facetUPC: true, facetGRid: true, facetISWC: true, facetWarning: true, facetLabel: true,
}

// Tempo bucket bounds in BPM: slow < 90, medium 90–119, fast >= 120.
const (
	tempoMediumFrom = 90
	tempoFastFrom   = 120
)

// fixedTags are always in the vocabulary, whatever the feed contains, so a
// negative request ("no vocals") stays expressible in an all-instrumental catalog.
var fixedTags = []string{
	"tempo:slow", "tempo:medium", "tempo:fast",
	"vocals:true", "vocals:false",
	"contains_ai:true", "contains_ai:false",
}

// Track is one indexed resource.
type Track struct {
	URI string
	// tags maps a facet to its values. A facet absent from the map is unknown.
	tags     map[string]map[string]bool
	bpm      *int
	duration *float64
	// title and artist are lower case; empty is unknown. title is music.title,
	// or the record's title when the track has none.
	title, artist string
	// language is the BCP 47 tag in lower case; empty is unknown.
	language string
	// releaseFirst and releaseLast are the first and last day of the release
	// date's period, as YYYY-MM-DD; empty is unknown.
	releaseFirst, releaseLast string
}

// Index is the loaded catalog. It is read-only after Load and safe for
// concurrent use.
type Index struct {
	tracks []Track
	vocab  map[string]bool
}

// musicPrefix starts every fora-music-v1 key in `ext`.
const musicPrefix = "music."

// LoadFile loads the index from a JSONL catalog feed file, as Load does.
func LoadFile(path string) (*Index, error) {
	raw, err := configuredfile.Read(path)
	if err != nil {
		return nil, fmt.Errorf("tagsearch: open %s: %w", path, err)
	}
	ix, err := Load(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return ix, nil
}

// Load builds the index from a JSONL catalog feed. A resource URI is
// catalogfeed.ResourceURI, https://domain/path, the URI the Exchange catalog stores for
// the same record. Records without any `music.<field>` key are skipped. A malformed feed,
// an invalid matching field, two tracks with one URI, or a feed with no indexed
// track is an error naming the record and field.
func Load(r io.Reader) (*Index, error) {
	records, err := catalogfeed.ParseJSONL(r)
	if err != nil {
		return nil, fmt.Errorf("tagsearch: %w", err)
	}
	ix := &Index{vocab: map[string]bool{}}
	seen := map[string]bool{}
	for _, rec := range records {
		uri := catalogfeed.ResourceURI(rec.Domain, rec.Path)
		meta, ok, err := musicOf(rec.Ext)
		if err != nil {
			return nil, fmt.Errorf("tagsearch: record %s: %w", uri, err)
		}
		if !ok {
			continue
		}
		if seen[uri] {
			return nil, fmt.Errorf("tagsearch: record %s: a second track with this URI", uri)
		}
		seen[uri] = true
		tr, err := trackFrom(uri, rec.Title, meta)
		if err != nil {
			return nil, fmt.Errorf("tagsearch: record %s: %w", uri, err)
		}
		ix.add(tr)
	}
	if len(ix.tracks) == 0 || len(ix.vocab) == 0 {
		return nil, errors.New("tagsearch: feed has no record with music.* matching metadata")
	}
	for _, t := range fixedTags {
		ix.vocab[t] = true
	}
	return ix, nil
}

// add indexes the track and puts its tags in the vocabulary, except the ones
// only filters match.
func (ix *Index) add(tr Track) {
	for facet, values := range tr.tags {
		if filterOnly[facet] {
			continue
		}
		for v := range values {
			ix.vocab[facet+":"+v] = true
		}
	}
	ix.tracks = append(ix.tracks, tr)
}

// Vocabulary returns every known tag, sorted.
func (ix *Index) Vocabulary() []string {
	out := make([]string, 0, len(ix.vocab))
	for t := range ix.vocab {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// Len returns the number of indexed tracks.
func (ix *Index) Len() int { return len(ix.tracks) }

func musicOf(ext json.RawMessage) (music.Music, bool, error) {
	var meta music.Music
	if len(ext) == 0 {
		return meta, false, nil
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(ext, &keys); err != nil {
		return meta, false, fmt.Errorf("ext: %w", err)
	}
	for k := range keys {
		if strings.HasPrefix(k, musicPrefix) {
			if err := json.Unmarshal(ext, &meta); err != nil {
				return meta, false, fmt.Errorf("ext music.*: %w", err)
			}
			return meta, true, nil
		}
	}
	return meta, false, nil
}

func trackFrom(uri, recordTitle string, m music.Music) (Track, error) {
	tr := Track{URI: uri, tags: map[string]map[string]bool{}, title: strings.ToLower(recordTitle)}
	if m.Title != nil {
		tr.title = strings.ToLower(*m.Title)
	}
	if m.Artist != nil {
		tr.artist = strings.ToLower(*m.Artist)
	}
	if err := tr.addIdentifiers(m); err != nil {
		return tr, err
	}
	if m.Genre != nil {
		if err := tr.add(facetGenre, "genre", []string{*m.Genre}); err != nil {
			return tr, err
		}
	}
	for _, f := range []struct {
		facet, field string
		values       []string
	}{
		{facetMood, "mood", m.Mood},
		{facetInstrument, "instruments", m.Instruments},
		{facetUse, "suitable_for", m.SuitableFor},
		{facetSubgenre, "subgenres", m.Subgenres},
		{facetTheme, "themes", m.Themes},
	} {
		if f.values != nil {
			if err := tr.add(f.facet, f.field, f.values); err != nil {
				return tr, err
			}
		}
	}
	if err := tr.addScalars(m); err != nil {
		return tr, err
	}
	err := tr.addRelease(m)
	return tr, err
}

// addIdentifiers records the exact-match fields, the record label and the
// language.
func (tr *Track) addIdentifiers(m music.Music) error {
	for _, f := range []struct {
		key   string
		value *string
	}{
		{"music.isrc", m.ISRC},
		{"music.upc", m.UPC},
		{"music.grid", m.GRid},
		{"music.iswc", m.ISWC},
		{"music.parental_warning", m.ParentalWarning},
	} {
		if f.value == nil {
			continue
		}
		id := identifierKeys[f.key]
		if !id.pattern.MatchString(*f.value) {
			return fmt.Errorf("ext %s: %q is not %s", f.key, *f.value, id.what)
		}
		tr.tags[id.facet] = map[string]bool{*f.value: true}
	}
	if m.Label != nil {
		if *m.Label == "" {
			return errors.New("ext music.label: must not be empty")
		}
		tr.tags[facetLabel] = map[string]bool{strings.ToLower(*m.Label): true}
	}
	if m.Language != nil {
		if !languagePattern.MatchString(*m.Language) {
			return fmt.Errorf("ext music.language: %q is not a BCP 47 tag", *m.Language)
		}
		tr.language = strings.ToLower(*m.Language)
	}
	return nil
}

// addRelease records the period of the release date.
func (tr *Track) addRelease(m music.Music) error {
	if m.ReleaseDate == nil {
		return nil
	}
	first, last, ok := period(*m.ReleaseDate)
	if !ok {
		return fmt.Errorf("ext music.release_date: %q is not a date in the form YYYY, YYYY-MM or YYYY-MM-DD", *m.ReleaseDate)
	}
	tr.releaseFirst, tr.releaseLast = first, last
	return nil
}

// addScalars records energy, vocals, AI content, bpm (with its tempo) and
// duration.
func (tr *Track) addScalars(m music.Music) error {
	if m.Energy != nil {
		if e := *m.Energy; !validEnergy(e) {
			return fmt.Errorf("ext music.energy: %q is not low, medium or high", e)
		}
		tr.tags[facetEnergy] = map[string]bool{*m.Energy: true}
	}
	if m.Vocals != nil {
		tr.tags[facetVocals] = map[string]bool{fmt.Sprint(*m.Vocals): true}
	}
	if m.ContainsAI != nil {
		tr.tags[facetContainsAI] = map[string]bool{fmt.Sprint(*m.ContainsAI): true}
	}
	if m.BPM != nil {
		bpm := *m.BPM
		if bpm <= 0 {
			return fmt.Errorf("ext music.bpm: %d is not a positive integer", bpm)
		}
		tr.bpm = &bpm
		tr.tags[facetTempo] = map[string]bool{tempoOf(bpm): true}
	}
	if d := m.DurationSeconds; d != nil {
		if *d <= 0 {
			return fmt.Errorf("ext music.duration_seconds: %v is not a positive number", *d)
		}
		tr.duration = d
	}
	return nil
}

// add records the values of one facet. An empty list is a known empty facet.
func (tr *Track) add(facet, field string, values []string) error {
	set := map[string]bool{}
	for _, v := range values {
		if !validLabel(v) {
			return fmt.Errorf("ext music.%s: %q must be non-empty, trimmed, with no upper- or title-case letter", field, v)
		}
		set[v] = true
	}
	tr.tags[facet] = set
	return nil
}

func tempoOf(bpm int) string {
	switch {
	case bpm >= tempoFastFrom:
		return "fast"
	case bpm >= tempoMediumFrom:
		return "medium"
	default:
		return "slow"
	}
}
