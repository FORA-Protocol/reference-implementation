package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/guardedfetch"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/bedrock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/catalogsearch"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/tagsearch"
)

// Settings of the in_memory catalog search provider: the Broker resolves a
// query against the catalog feed through the model. The model, the result
// limit and at least one feed source, a file or an https URL, are required.
const (
	envInMemoryCatalogFile = "BROKER_IN_MEMORY_CATALOG_FILE"
	envInMemoryCatalogURL  = "BROKER_IN_MEMORY_CATALOG_URL"
	envInMemoryModel       = "BROKER_IN_MEMORY_MODEL"
	envInMemoryResultLimit = "BROKER_IN_MEMORY_RESULT_LIMIT"
)

const (
	// feedFetchTimeout bounds the whole fetch of the feed at start.
	feedFetchTimeout = 30 * time.Second
	// maxFeedBytes is the largest feed the Broker reads over HTTPS. A larger one
	// is refused, not cut, so the index never holds part of a catalog.
	maxFeedBytes = 64 << 20
)

type queryConfig struct {
	// catalogFile is the content of the file BROKER_IN_MEMORY_CATALOG_FILE
	// names, nil when the setting is unset.
	catalogFile []byte
	catalogURL  *url.URL
	model       string
	limit       int
}

// queryConfigFromEnv reads the settings. Every setting that is missing or
// invalid is named in one error.
func queryConfigFromEnv() (queryConfig, error) {
	catalogFile, fileErr := runhttp.EnvFile(envInMemoryCatalogFile)
	cfg := queryConfig{
		catalogFile: catalogFile,
		model:       runhttp.EnvTrimmed(envInMemoryModel),
	}
	var problems, missing []string
	if fileErr != nil {
		problems = append(problems, fileErr.Error())
	}
	if raw := runhttp.EnvTrimmed(envInMemoryCatalogURL); raw != "" {
		u, err := feedURL(raw)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", envInMemoryCatalogURL, err))
		}
		cfg.catalogURL = u
	} else if cfg.catalogFile == nil && fileErr == nil {
		missing = append(missing, envInMemoryCatalogFile+" or "+envInMemoryCatalogURL)
	}
	if cfg.model == "" {
		missing = append(missing, envInMemoryModel)
	}
	limit, problem := resultLimit()
	cfg.limit = limit
	switch problem {
	case "":
	case "missing":
		missing = append(missing, envInMemoryResultLimit)
	default:
		problems = append(problems, fmt.Sprintf("%s=%s", envInMemoryResultLimit, problem))
	}
	if len(missing) > 0 {
		problems = append(problems,
			fmt.Sprintf("%s=%s requires %s", envQueryProvider, providerInMemory, strings.Join(missing, " and ")))
	}
	if len(problems) > 0 {
		return cfg, errors.New(strings.Join(problems, "; "))
	}
	return cfg, nil
}

// resultLimit reads the result limit under the rule every provider shares.
// The problem is "missing" when the setting is unset.
func resultLimit() (int, string) {
	raw := runhttp.EnvTrimmed(envInMemoryResultLimit)
	if raw == "" {
		return 0, "missing"
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Sprintf("%q: not a whole number", raw)
	}
	return n, catalogsearch.LimitProblem(n)
}

// feedURL parses the feed address: https, with a host and no credentials.
func feedURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if err := guardedfetch.CheckAddress(u); err != nil {
		return nil, err
	}
	if u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("%s: want an https URL", guardedfetch.RedactedURL(u))
	}
	return u, nil
}

// buildInMemorySearcher returns the tag search over the catalog feed.
func buildInMemorySearcher(ctx context.Context, logger *slog.Logger) (catalogsearch.Searcher, error) {
	cfg, err := queryConfigFromEnv()
	if err != nil {
		return nil, err
	}
	index, err := loadCatalog(ctx, cfg, http.DefaultTransport)
	if err != nil {
		return nil, err
	}
	extractor, err := bedrock.NewFromDefaultConfig(ctx, cfg.model)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("%s=%s", envQueryProvider, providerInMemory), err)
	}
	feedAddress := ""
	if cfg.catalogURL != nil {
		feedAddress = cfg.catalogURL.String()
	}
	logger.Info("broker.query_discovery.enabled", "provider", providerInMemory,
		"catalog_file_bytes", len(cfg.catalogFile), "catalog_url", feedAddress,
		"tracks", index.Len(), "model", cfg.model, "result_limit", cfg.limit)
	return tagsearch.NewSearcher(index, extractor, cfg.limit), nil
}

// loadCatalog builds one index from every configured source: the file's
// content, which queryConfigFromEnv read, then the feed at the URL, fetched
// through transport. A feed that cannot be fetched stops the start.
func loadCatalog(ctx context.Context, cfg queryConfig, transport http.RoundTripper) (*tagsearch.Index, error) {
	var sources []io.Reader
	var names []string
	if cfg.catalogFile != nil {
		sources = append(sources, bytes.NewReader(cfg.catalogFile), strings.NewReader("\n"))
		names = append(names, envInMemoryCatalogFile)
	}
	if cfg.catalogURL != nil {
		body, err := fetchFeed(ctx, transport, cfg.catalogURL)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", envInMemoryCatalogURL, err)
		}
		sources = append(sources, bytes.NewReader(body))
		names = append(names, envInMemoryCatalogURL)
	}
	index, err := tagsearch.Load(io.MultiReader(sources...))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", strings.Join(names, " and "), err)
	}
	return index, nil
}

// fetchFeed reads the feed at u. It follows no redirect, so the feed comes
// from the address the operator named, and it refuses a feed larger than
// maxFeedBytes. The address is the operator's own configuration, so the
// address guard for third-party documents does not apply.
func fetchFeed(ctx context.Context, transport http.RoundTripper, u *url.URL) ([]byte, error) {
	client := &http.Client{Transport: transport, Timeout: feedFetchTimeout, CheckRedirect: guardedfetch.RefuseRedirect}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), http.NoBody)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: status %d, want 200", guardedfetch.RedactedURL(u), resp.StatusCode)
	}
	return guardedfetch.ReadCapped(resp.Body, maxFeedBytes)
}
