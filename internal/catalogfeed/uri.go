package catalogfeed

import "strings"

// ResourceURI is the address a catalog page is stored and sold under: https,
// "://", then the page's key (ResourceKey).
//
// It is here, beside the feed the Exchange and the Broker both read, because
// both build it and must build the same bytes. The Exchange stores every row under
// it, and the Broker's in-memory search answers a query with it. A search match
// whose URI differs from the one the Exchange holds is a resource the Exchange
// does not know, so a discovery for it finds nothing.
func ResourceURI(domain, path string) string {
	return "https" + schemeSeparator + ResourceKey(domain, path)
}

// schemeSeparator ends the scheme of every catalog URI.
const schemeSeparator = "://"

// ResourceKeyOf is the key of a stored catalog URI, the inverse of
// ResourceURI: the URI with its leading "<scheme>://" removed, never parsed or
// decoded. It takes any scheme, so a row stored under http by an earlier build
// still yields its key. It reports false for a URI that carries no scheme.
func ResourceKeyOf(uri string) (string, bool) {
	_, key, ok := strings.Cut(uri, schemeSeparator)
	return key, ok
}

// ResourceKey is a catalog page's address without its scheme: the page's
// domain, then its path, the bytes exactly as the feed carried them, with
// nothing parsed, decoded or case-folded. The Exchange's import compares pages
// by it, so it is built here, from the same bytes ResourceURI joins.
func ResourceKey(domain, path string) string {
	return domain + path
}
