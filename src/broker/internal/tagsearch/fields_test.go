package tagsearch_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/tagsearch"
)

// releaseIndex holds the v1.2.1 fields: p is "Galaxy Drift" by Nova Orbit,
// q and r are by Example Ensemble, and s carries only a genre. The record
// title of r stands in for its missing music.title.
func releaseIndex(t *testing.T) *tagsearch.Index {
	t.Helper()
	feed := strings.Join([]string{
		feedLine("/p", `{"artist":"Nova Orbit","title":"Galaxy Drift","genre":"electronica","subgenres":["downtempo"],`+
			`"themes":["space"],"upc":"020123456782","grid":"A10302B0001234567D","iswc":"T0345246801",`+
			`"label":"Example Records","language":"pt-BR","parental_warning":"not_explicit","contains_ai":false,`+
			`"release_date":"2015-06-17"}`),
		feedLine("/q", `{"artist":"Example Ensemble","title":"Harbour Lights","genre":"jazz","themes":["christmas"],`+
			`"label":"EXAMPLE RECORDS","language":"pt-PT","parental_warning":"explicit","contains_ai":true,`+
			`"release_date":"2015"}`),
		`{"domain":"music.example","path":"/r","title":"Night Ferry — Example Ensemble","terms":[],` +
			`"ext":{"music.artist":"Example Ensemble","music.genre":"jazz","music.language":"zha","music.release_date":"2019-02"}}`,
		feedLine("/s", `{"genre":"jazz"}`),
	}, "\n")
	ix, err := tagsearch.Load(strings.NewReader(feed))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return ix
}

func TestMatchFilteredNewKeys(t *testing.T) {
	ix := releaseIndex(t)
	cases := []struct {
		name    string
		filters map[string]any
		want    []string
	}{
		{"upc", map[string]any{"music.upc": "020123456782"}, []string{uri("/p")}},
		{"grid", map[string]any{"music.grid": []any{"A10302B0001234567D"}}, []string{uri("/p")}},
		{"iswc", map[string]any{"music.iswc": "T0345246801"}, []string{uri("/p")}},
		{"parental warning", map[string]any{"music.parental_warning": "explicit"}, []string{uri("/q")}},
		{"label ignores case", map[string]any{"music.label": "example records"}, []string{uri("/p"), uri("/q")}},
		{"label is otherwise exact", map[string]any{"music.label": "Example"}, nil},
		{"language prefix", map[string]any{"music.language": "pt"}, []string{uri("/p"), uri("/q")}},
		{"language with region", map[string]any{"music.language": "PT-br"}, []string{uri("/p")}},
		{"language stops at a hyphen", map[string]any{"music.language": "zh"}, nil},
		{"subgenre", map[string]any{"music.subgenres": "downtempo"}, []string{uri("/p")}},
		{"theme", map[string]any{"music.themes": []any{"christmas", "space"}}, []string{uri("/p"), uri("/q")}},
		{"no AI content", map[string]any{"music.contains_ai": false}, []string{uri("/p")}},
		{
			"a year inside the range",
			map[string]any{"music.release_date_range": "2010/2019"},
			[]string{uri("/p"), uri("/q"), uri("/r")},
		},
		{
			"a year is not inside a month range",
			map[string]any{"music.release_date_range": "2015-06/"},
			[]string{uri("/p"), uri("/r")},
		},
		{"an end bound covers its year", map[string]any{"music.release_date_range": "/2015"}, []string{uri("/p"), uri("/q")}},
		{
			"an end bound covers its month",
			map[string]any{"music.release_date_range": "/2019-02"},
			[]string{uri("/p"), uri("/q"), uri("/r")},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, err := tagsearch.ParseFilters(tc.filters)
			if err != nil {
				t.Fatalf("ParseFilters: %v", err)
			}
			if got := ix.MatchFiltered(tagsearch.Extraction{}, f); !slices.Equal(got, tc.want) {
				t.Errorf("MatchFiltered = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestParseFiltersRefusesMalformedNewKeys(t *testing.T) {
	for key, value := range map[string]any{
		"music.upc":                "ABC",
		"music.grid":               "A1-0302B0-001234567-D",
		"music.iswc":               "T-034.524.680-1",
		"music.parental_warning":   "clean",
		"music.label":              "",
		"music.language":           "pt_BR",
		"music.subgenres":          []any{},
		"music.themes":             "Space",
		"music.contains_ai":        "no",
		"music.release_date_range": "2015-2019",
	} {
		_, err := tagsearch.ParseFilters(map[string]any{key: value})
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%s=%v: err = %v, want an error naming the key", key, value, err)
		}
	}
	for _, value := range []string{"2015-13/", "/2015-02-30", "2019/2015", "/", "2015", "2015/2016/2017", "15/"} {
		if _, err := tagsearch.ParseFilters(map[string]any{"music.release_date_range": value}); err == nil {
			t.Errorf("release_date_range %q was accepted", value)
		}
	}
}

func TestMatchArtistAndTitle(t *testing.T) {
	ix := releaseIndex(t)
	cases := []struct {
		name string
		e    tagsearch.Extraction
		want []string
	}{
		{"artist only", tagsearch.Extraction{Artist: ptr("example ensemble")}, []string{uri("/q"), uri("/r")}},
		{"title only", tagsearch.Extraction{Title: ptr("Galaxy Drift")}, []string{uri("/p")}},
		{"the record title stands in", tagsearch.Extraction{Title: ptr("night ferry")}, []string{uri("/r")}},
		{
			"artist and a tag",
			tagsearch.Extraction{Artist: ptr("Ensemble"), Include: []string{"theme:christmas"}},
			[]string{uri("/q")},
		},
		{"a name no track has", tagsearch.Extraction{Artist: ptr("Nobody")}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ix.Match(tc.e); !slices.Equal(got, tc.want) {
				t.Errorf("Match = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestVocabularyKeepsFilterOnlyFieldsOut(t *testing.T) {
	v := releaseIndex(t).Vocabulary()
	for _, want := range []string{"subgenre:downtempo", "theme:space", "contains_ai:true"} {
		if !slices.Contains(v, want) {
			t.Errorf("vocabulary lacks %q", want)
		}
	}
	for _, facet := range []string{"upc:", "grid:", "iswc:", "label:", "parental_warning:"} {
		if i := slices.IndexFunc(v, func(tag string) bool { return strings.HasPrefix(tag, facet) }); i >= 0 {
			t.Errorf("vocabulary holds the filter-only tag %q", v[i])
		}
	}
}

// countingExtractor returns the same extraction for every query and counts
// the calls.
type countingExtractor struct {
	e     tagsearch.Extraction
	calls int
}

func (x *countingExtractor) Extract(context.Context, string, []string) (tagsearch.Extraction, error) {
	x.calls++
	return x.e, nil
}

func TestSearcherCutsAtTheLimit(t *testing.T) {
	x := &countingExtractor{e: tagsearch.Extraction{Include: []string{"genre:jazz"}}}
	got, err := tagsearch.NewSearcher(releaseIndex(t), x, 2).Search(context.Background(), "jazz", tagsearch.Filters{})
	if err != nil || !slices.Equal(got, []string{uri("/q"), uri("/r")}) {
		t.Errorf("Search = %v, %v; want the first two of three jazz tracks", got, err)
	}
}

func TestSearcherAsksTheModelOncePerQuery(t *testing.T) {
	x := &countingExtractor{e: tagsearch.Extraction{Include: []string{"genre:jazz"}}}
	s := tagsearch.NewSearcher(releaseIndex(t), x, 20)
	first, _ := s.Search(context.Background(), "jazz", tagsearch.Filters{})
	again, _ := s.Search(context.Background(), "jazz", tagsearch.Filters{})
	if _, err := s.Search(context.Background(), "other", tagsearch.Filters{}); err != nil {
		t.Fatal(err)
	}
	if x.calls != 2 || !slices.Equal(first, again) {
		t.Errorf("calls = %d, results %v then %v; want 2 calls and one order", x.calls, first, again)
	}
}
