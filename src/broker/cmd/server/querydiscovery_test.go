package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/guardedfetch"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/testfile"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/catalogsearch"
)

// queryEnv sets the provider and its in_memory settings, and isolates the AWS
// configuration chain from the developer's machine: no shared config or
// credentials file, and the region given (empty means none).
func queryEnv(t *testing.T, provider, file, model, region string) {
	t.Helper()
	t.Setenv(envQueryProvider, provider)
	t.Setenv(envInMemoryCatalogFile, file)
	t.Setenv(envInMemoryModel, model)
	t.Setenv(envInMemoryCatalogURL, "")
	t.Setenv(envInMemoryResultLimit, "20")
	missing := filepath.Join(t.TempDir(), "absent")
	t.Setenv("AWS_CONFIG_FILE", missing)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", missing)
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_REGION", region)
	t.Setenv("AWS_DEFAULT_REGION", "")
}

const validFeed = `{"domain":"music.example","path":"/a.mp3","terms":[],"ext":{"music.genre":"soundtrack"}}`

func TestBuildQuerySearcherDisabled(t *testing.T) {
	for _, provider := range []string{"", "none"} {
		queryEnv(t, provider, "", "", "")
		s, err := buildQuerySearcher(context.Background(), testutil.DiscardLogger())
		if err != nil || s != nil {
			t.Errorf("provider %q: searcher = %v, err = %v; want nil, nil", provider, s, err)
		}
	}
}

func TestBuildQuerySearcherEnabled(t *testing.T) {
	queryEnv(t, "in_memory", testfile.Write(t, "feed.jsonl", []byte(validFeed)), "amazon.nova-lite-v1:0", "us-east-1")
	s, err := buildQuerySearcher(context.Background(), testutil.DiscardLogger())
	if err != nil || s == nil {
		t.Fatalf("searcher = %v, err = %v; want a searcher", s, err)
	}
}

// Every configuration problem refuses startup with an error naming it.
func TestBuildQuerySearcherRefusesIncompleteConfig(t *testing.T) {
	feed := testfile.Write(t, "feed.jsonl", []byte(validFeed))
	cases := []struct {
		name, provider, file, model, region string
		want                                []string
	}{
		{"unknown provider", "yes", feed, "m", "us-east-1", []string{envQueryProvider, `"yes"`, "elasticsearch"}},
		{"the retired switch value", "on", feed, "m", "us-east-1", []string{envQueryProvider, `"on"`}},
		{"the retired provider value", "llm", feed, "m", "us-east-1", []string{envQueryProvider, `"llm"`, "in_memory"}},
		{
			"nothing configured",
			"in_memory",
			"",
			"",
			"us-east-1",
			[]string{envInMemoryCatalogFile + " or " + envInMemoryCatalogURL, envInMemoryModel},
		},
		{"no model", "in_memory", feed, "", "us-east-1", []string{envInMemoryModel}},
		{"missing file", "in_memory", feed + ".absent", "m", "us-east-1", []string{envInMemoryCatalogFile, "absent"}},
		{
			"invalid feed",
			"in_memory",
			testfile.Write(t, "feed.jsonl", []byte(`{"domain":`)),
			"m",
			"us-east-1",
			[]string{envInMemoryCatalogFile},
		},
		{
			"no music records",
			"in_memory",
			testfile.Write(t, "feed.jsonl", []byte(`{"domain":"d","path":"/p","terms":[]}`)),
			"m",
			"us-east-1",
			[]string{envInMemoryCatalogFile, "music.*"},
		},
		{"no region", "in_memory", feed, "m", "", []string{envQueryProvider, "AWS_REGION"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			queryEnv(t, tc.provider, tc.file, tc.model, tc.region)
			s, err := buildQuerySearcher(context.Background(), testutil.DiscardLogger())
			assertBootRefusal(t, s, err, tc.want...)
		})
	}
}

// assertBootRefusal fails unless the build refused to start, with an error that
// names each of wants.
func assertBootRefusal(t *testing.T, s catalogsearch.Searcher, err error, wants ...string) {
	t.Helper()
	if err == nil || s != nil {
		t.Fatalf("searcher = %v, err = %v; want a startup error", s, err)
	}
	for _, w := range wants {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q does not name %q", err, w)
		}
	}
}

// The result limit is required and follows the rule every provider shares.
func TestBuildQuerySearcherRefusesBadResultLimit(t *testing.T) {
	for value, want := range map[string]string{
		"":     envInMemoryResultLimit,
		"0":    "want 1 to 256",
		"257":  "want 1 to 256",
		"many": "not a whole number",
	} {
		queryEnv(t, "in_memory", testfile.Write(t, "feed.jsonl", []byte(validFeed)), "m", "us-east-1")
		t.Setenv(envInMemoryResultLimit, value)
		s, err := buildQuerySearcher(context.Background(), testutil.DiscardLogger())
		assertBootRefusal(t, s, err, envInMemoryResultLimit, want)
	}
}

// The feed URL must be https and carry no credentials.
func TestBuildQuerySearcherRefusesBadFeedURL(t *testing.T) {
	for value, want := range map[string]string{
		"http://music.example/feed.jsonl":       "want an https URL",
		"music.example/feed.jsonl":              "want an https URL",
		"https://user:pw@music.example/f.jsonl": "credentials",
	} {
		queryEnv(t, "in_memory", "", "m", "us-east-1")
		t.Setenv(envInMemoryCatalogURL, value)
		s, err := buildQuerySearcher(context.Background(), testutil.DiscardLogger())
		assertBootRefusal(t, s, err, envInMemoryCatalogURL, want)
		if strings.Contains(err.Error(), "pw@") {
			t.Errorf("error %q prints the credentials", err)
		}
	}
}

// feedServer serves the feed at /feed.jsonl, a redirect to it at /moved, and
// a body one byte over the cap at /huge.
func feedServer(t *testing.T, feed string) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/feed.jsonl":
			_, _ = w.Write([]byte(feed))
		case "/moved":
			http.Redirect(w, r, "/feed.jsonl", http.StatusFound)
		case "/huge":
			_, _ = w.Write(bytes.Repeat([]byte(" "), maxFeedBytes+1))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func catalogConfig(t *testing.T, file []byte, address string) queryConfig {
	t.Helper()
	cfg := queryConfig{catalogFile: file, limit: 20}
	if address != "" {
		u, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		cfg.catalogURL = u
	}
	return cfg
}

// The file and the fetched feed load into one index.
func TestLoadCatalogJoinsFileAndURL(t *testing.T) {
	srv := feedServer(t, `{"domain":"music.example","path":"/b.mp3","terms":[],"ext":{"music.genre":"jazz"}}`)
	cfg := catalogConfig(t, []byte(validFeed), srv.URL+"/feed.jsonl")
	index, err := loadCatalog(context.Background(), cfg, srv.Client().Transport)
	if err != nil || index.Len() != 2 {
		t.Fatalf("index = %v, err = %v; want two tracks", index, err)
	}
}

// A feed source that redirects, is too large, answers an error, or repeats a
// track of the other source stops the start, naming the source.
func TestLoadCatalogRefusesBadFeeds(t *testing.T) {
	srv := feedServer(t, validFeed)
	for name, tc := range map[string]struct {
		file []byte
		path string
		want string
	}{
		"a redirect":          {nil, "/moved", guardedfetch.ErrRedirectRefused.Error()},
		"a feed over the cap": {nil, "/huge", guardedfetch.ErrTooLarge.Error()},
		"an error status":     {nil, "/absent", "status 404"},
		"a track in both":     {[]byte(validFeed), "/feed.jsonl", "a second track with this URI"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := catalogConfig(t, tc.file, srv.URL+tc.path)
			index, err := loadCatalog(context.Background(), cfg, srv.Client().Transport)
			if err == nil || index != nil {
				t.Fatalf("index = %v, err = %v; want a refusal", index, err)
			}
			for _, w := range []string{envInMemoryCatalogURL, tc.want} {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not name %q", err, w)
				}
			}
		})
	}
}
