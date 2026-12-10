package tagsearch

import (
	"context"
	"sync"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/catalogsearch"
)

// Extractor turns a query into an extraction, given the vocabulary.
type Extractor interface {
	Extract(ctx context.Context, query string, vocabulary []string) (Extraction, error)
}

// cacheSize bounds the extraction cache.
const cacheSize = 1000

// Searcher resolves a free-text query to catalog URIs: the extractor turns
// the query into tags, and the index matches them. It keeps each query's
// extraction, so a repeated query skips the model and gets the same answer.
type Searcher struct {
	index     *Index
	extractor Extractor
	vocab     []string
	limit     int

	mu    sync.Mutex
	cache map[string]Extraction
}

// NewSearcher returns a Searcher over index using extractor, which returns at
// most limit URIs per search.
func NewSearcher(index *Index, extractor Extractor, limit int) *Searcher {
	return &Searcher{
		index: index, extractor: extractor, vocab: index.Vocabulary(), limit: limit,
		cache: map[string]Extraction{},
	}
}

// extract asks the extractor, or returns the extraction it gave for the same
// query before. The vocabulary is fixed after load, so the query is the key.
// A failure is not kept.
func (s *Searcher) extract(ctx context.Context, query string) (Extraction, error) {
	s.mu.Lock()
	e, ok := s.cache[query]
	s.mu.Unlock()
	if ok {
		return e, nil
	}
	e, err := s.extractor.Extract(ctx, query, s.vocab)
	if err != nil {
		return Extraction{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.cache) >= cacheSize {
		// Emptied whole when full; an LRU would keep frequent queries, if the hit rate ever matters.
		clear(s.cache)
	}
	s.cache[query] = e
	return e, nil
}

// Parse is the search's filter vocabulary: fora-music-v1's, as MusicVocabulary
// reads it.
func (s *Searcher) Parse(raw map[string]any) (catalogsearch.Filters, error) {
	return MusicVocabulary{}.Parse(raw)
}

// Search returns the matching URIs, best first, at most the limit of them. f
// must be what Parse returned;
// anything else is catalogsearch.ErrForeignFilters. Without filters it matches
// the query's tags as Match does. With filters it returns the tracks that pass
// every filter, ranked by the query's tags (MatchFiltered), and asks the
// extractor only when there is a query. An empty result means nothing matched.
// An extractor failure is returned unchanged.
func (s *Searcher) Search(ctx context.Context, query string, f catalogsearch.Filters) ([]string, error) {
	filters, ok := f.(Filters)
	if !ok {
		return nil, catalogsearch.ErrForeignFilters
	}
	var e Extraction
	if query != "" || filters.Empty() {
		var err error
		if e, err = s.extract(ctx, query); err != nil {
			return nil, err
		}
	}
	e = s.index.Known(e)
	var uris []string
	if filters.Empty() {
		uris = s.index.Match(e)
	} else {
		uris = s.index.MatchFiltered(e, filters)
	}
	reqctx.FromContext(ctx).InfoContext(ctx, "broker.query_search",
		"include", e.Include, "exclude", e.Exclude, "artist", e.Artist, "title", e.Title,
		"min_bpm", e.MinBPM, "max_bpm", e.MaxBPM,
		"min_duration_seconds", e.MinDuration, "max_duration_seconds", e.MaxDuration,
		"filters", filters.AnyOf, "filter_languages", filters.Languages,
		"filter_min_bpm", filters.MinBPM, "filter_max_bpm", filters.MaxBPM,
		"filter_min_duration_seconds", filters.MinDuration, "filter_max_duration_seconds", filters.MaxDuration,
		"filter_release_from", filters.ReleaseFrom, "filter_release_to", filters.ReleaseTo,
		"matches", len(uris), "limit", s.limit)
	return uris[:min(len(uris), s.limit)], nil
}
