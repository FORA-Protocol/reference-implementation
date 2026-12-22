package service

// Converting a wire ResourceEntry into the stored CatalogEntry shape. Split from
// catalog.go because these are pure functions over the two message shapes — no
// receiver, no service state, no IO — and the service file is about the push and
// rebuild flows that call them.

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"google.golang.org/protobuf/reflect/protopath"
	"google.golang.org/protobuf/reflect/protorange"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/catalogid"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/metadatacodec"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/termscodec"
)

// siteDomainFromURI recovers the publisher site a stored catalog URI belongs to
// — the key of its fora.publisher_domains row.
//
// entryFromProto builds the URI as "https://" + domain + path
// (catalogid.Page.URI) and stores it only when authorityIsDomain holds, so
// url.Host returns exactly the domain the push carried. Host and not Hostname:
// Hostname strips a port, and a domain that carried one would then miss its
// registration.
func siteDomainFromURI(uri string) (string, error) {
	parsed, err := url.Parse(uri)
	if err != nil {
		return "", fmt.Errorf("parse catalog uri %q: %w", uri, err)
	}
	if parsed.Host == "" {
		return "", fmt.Errorf("catalog uri %q names no host", uri)
	}
	return parsed.Host, nil
}

// entryFromProto converts a ResourceEntry message into the repo.CatalogEntry
// shape, materializing the stable resource_id and the pricing JSON payload. It
// first refuses an entry holding text the catalog cannot store
// (unstorableTextError), before anything reads or writes that text.
func entryFromProto(tenantID string, e *forav1.ResourceEntry) (repo.CatalogEntry, error) {
	if field, found := nulTextField(e); found {
		return repo.CatalogEntry{}, &unstorableTextError{field: field}
	}
	if e.GetDomain() == "" || e.GetPath() == "" {
		return repo.CatalogEntry{}, fmt.Errorf("missing domain/path")
	}
	page := catalogid.Page{
		TenantID: tenantID, Domain: e.GetDomain(), Path: e.GetPath(), ContentID: e.GetContentId(),
	}
	uri := page.URI()
	if err := authorityIsDomain(uri, e.GetDomain()); err != nil {
		return repo.CatalogEntry{}, err
	}
	terms, err := termscodec.Marshal(e.GetTerms())
	if err != nil {
		return repo.CatalogEntry{}, fmt.Errorf("marshal terms: %w", err)
	}
	metadata, err := metadatacodec.Marshal(e)
	if err != nil {
		return repo.CatalogEntry{}, fmt.Errorf("marshal metadata: %w", err)
	}
	return repo.CatalogEntry{
		ResourceID: page.ResourceID(),
		TenantID:   tenantID,
		URI:        uri,
		URIPrefix:  uri,
		// pricing is the legacy catalog.pricing JSONB column (NOT NULL). It no
		// longer carries offer/billing price — pricing is derived per-request
		// from the selected LicenseTerm. A neutral sentinel keeps the
		// NOT NULL column satisfied without re-introducing a hardcoded default;
		// no code path reads it for price.
		PricingJSON:    legacyPricingSentinel,
		TermsJSON:      terms,
		DeliveryMethod: "INSTRUCTIONS",
		MetadataJSON:   metadata,
		// Stored in its own column, not in MetadataJSON: metadatacodec.Marshal
		// projects only the extension-metadata fields and excludes the title by
		// design. An empty pushed title is normalized to nil so the column stays
		// NULL and Offer.title stays unset, rather than becoming a
		// present-but-empty field.
		Title: titleOrNil(e.GetTitle()),
	}, nil
}

// unstorableTextError refuses an entry that holds U+0000 (NUL) in any text
// value: a string field, a list element, a map value or a map key, at any depth.
// PostgreSQL stores neither form the catalog writes. A text column refuses the
// byte, and protojson writes it into the jsonb documents as the escape \u0000,
// which jsonb refuses. The protocol accepts U+0000 in every field it gives no
// pattern, such as title, content_id, ext and a term's scopes, so without this
// refusal such an entry failed its whole push as an internal error. Other
// control characters are stored as sent.
//
// The message names the field only, never its value or a map key, so it is safe
// to return to the caller and to log: it echoes no caller text.
type unstorableTextError struct{ field string }

func (e *unstorableTextError) Error() string {
	return e.field + " contains the NUL character U+0000, which the catalog cannot store"
}

// rejectionDetail is the part of an entryFromProto refusal the caller is told
// beside the invalid_entry reason. Only an unstorableTextError has one, because
// only its message is written for the caller: it names the field and quotes no
// caller text. The other conversion errors are written for the log. They quote
// the joined URI back in URL-parser wording, carry protojson's wording, or say
// only that the domain or the path is missing.
func rejectionDetail(err error) string {
	if e, ok := errors.AsType[*unstorableTextError](err); ok {
		return e.Error()
	}
	return ""
}

// nulTextField walks every value the entry carries and reports where the first
// U+0000 sits, as fieldPathOf renders it, and whether there is one. It reads
// string values and string map keys. A map key appears only as a step of the
// path, never as a value of its own, so a walk over values alone would miss a
// U+0000 in an ext key. The walk is stable (fields in number order, map keys
// sorted), so the same entry always names the same field.
func nulTextField(e *forav1.ResourceEntry) (string, bool) {
	var field string
	found := false
	// Range returns nil here: the callback returns only nil or Terminate.
	_ = protorange.Options{Stable: true}.Range(e.ProtoReflect(), func(p protopath.Values) error {
		last := p.Index(-1)
		if !holdsNUL(last.Value.Interface()) && !keyHoldsNUL(last.Step) {
			return nil
		}
		field, found = fieldPathOf(p.Path), true
		return protorange.Terminate
	}, nil)
	return field, found
}

// holdsNUL reports whether v is a string that contains U+0000.
func holdsNUL(v any) bool {
	s, ok := v.(string)
	return ok && strings.ContainsRune(s, 0)
}

// keyHoldsNUL reports whether step is a map key that contains U+0000.
func keyHoldsNUL(step protopath.Step) bool {
	return step.Kind() == protopath.MapIndexStep && holdsNUL(step.MapIndex().Interface())
}

// fieldPathOf renders where a value sits, relative to the ResourceEntry, in the
// form the term check's log line and the SDK's entry verdict use: field names
// joined by dots, each list index in brackets (terms[0].scopes[1]). It stops at
// a field of a google.protobuf message, so a Struct reads as the field that
// holds it (ext, attestations[0].claims) rather than as the Struct's own
// fields. It also stops at a map key, which it never renders.
func fieldPathOf(path protopath.Path) string {
	var b strings.Builder
	for _, step := range path[1:] {
		switch step.Kind() {
		case protopath.FieldAccessStep:
			fd := step.FieldDescriptor()
			if fd.ContainingMessage().FullName().Parent() == "google.protobuf" {
				return b.String()
			}
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			b.WriteString(string(fd.Name()))
		case protopath.ListIndexStep:
			b.WriteString("[" + strconv.Itoa(step.ListIndex()) + "]")
		default:
			return b.String()
		}
	}
	return b.String()
}

// authorityIsDomain refuses a catalog URI that does not name exactly the domain
// it was built from: a URI that does not parse, one that carries userinfo, or
// one whose parsed host (with any port) is not the domain.
//
// entryFromProto builds the URI by concatenation, so the domain and the path
// decide which host it names, and the two can disagree: "a.example" joined
// with "@b.example/x" names b.example, with "a.example" left over as userinfo.
// The two halves of the push would then key on different sites. The site
// lookup and both manifest gates read the URI's host (siteDomainFromURI), while
// a resource id is scoped by the pushed domain (catalogid.Page.ResourceID). A
// contributor of b.example could store a row under an id scoped to a.example,
// and a.example's own later push of that content id would be refused, because
// the id would already hold another URI. Refusing the disagreement here makes
// the site the gates check and the site the row is keyed by the same site.
//
// It is defense in depth. The wire rules on ResourceEntry.domain (a bare host)
// and ResourceEntry.path (an absolute path) refuse every userinfo or host-moving
// shape first, and every mount this Exchange builds runs them; the check is
// kept so the guarantee holds in the service whatever fronts it. It is not a
// copy of those rules: it compares the parsed host, so a domain the shape rule
// refuses but that is still a usable host (a trailing root dot, an underscore,
// a bracketed IPv6 literal, port zero) passes here and is refused by the
// registration lookup instead, and a query, fragment or whitespace in the path
// stays the wire rule's to refuse. The parse failure, unlike the other two, is
// reachable through the RPC: the path rule admits a "%" that is not followed by
// two hex digits, and no URL parser reads one.
func authorityIsDomain(uri, domain string) error {
	parsed, err := url.Parse(uri)
	if err != nil {
		return fmt.Errorf("parse catalog uri %q: %w", uri, err)
	}
	if parsed.User != nil {
		return fmt.Errorf("catalog uri %q carries userinfo", uri)
	}
	if parsed.Host != domain {
		return fmt.Errorf("catalog uri %q names host %q, not the pushed domain %q", uri, parsed.Host, domain)
	}
	return nil
}

// titleOrNil maps a pushed ResourceEntry.title onto the nullable stored title.
// The proto field is optional, so an absent title already arrives as "", and an
// explicitly-empty one is treated the same way: neither is a title.
func titleOrNil(title string) *string {
	if title == "" {
		return nil
	}
	return &title
}

// legacyPricingSentinel is the value written into the NOT NULL catalog.pricing
// JSONB column now that offer/billing pricing is derived from the selected
// LicenseTerm rather than a stored pricing blob. It exists only to
// satisfy the column constraint until the column is dropped in a later schema
// change; nothing reads it for price.
var legacyPricingSentinel = []byte(`{}`)

// uriFromEntry reconstructs the URI from an entry even when the proto is
// missing fields — used only for the rejection message so invalid pushes show
// up as "uri": "" rather than being silently dropped.
func uriFromEntry(e *forav1.ResourceEntry) string {
	if e.GetDomain() == "" && e.GetPath() == "" {
		return ""
	}
	return catalogid.Page{Domain: e.GetDomain(), Path: e.GetPath()}.URI()
}
