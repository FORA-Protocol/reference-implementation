//go:build integration

package transport_test

import (
	"strings"
	"testing"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
)

// PostgreSQL cannot store U+0000 (NUL) in either column type the catalog uses.
// A text column refuses the byte, and protojson writes it into a jsonb document
// as the escape \u0000, which jsonb refuses too. The protocol accepts U+0000 in
// every ResourceEntry field it gives no pattern: title, content_id, the ext
// document and a term's scopes among them. So the Exchange refuses such an
// entry itself, as the per-entry invalid_entry rejection, before any read or
// write uses its text. The push answers InvalidArgument, names the entry and
// the field, and stores nothing.
//
// Fields that carry a wire pattern, such as domain and path and a term's tokens
// and prices, refuse U+0000 at the wire, before the service runs. The service
// package's TestPushResources_RefusesNULInADomainOrPathBelowTheWire pushes it in
// domain and path below the wire.
//
// Each test drives the push through the public RPC and reads the outcome back
// through the public RPC:
//
//	write leg  PushResources RPC → validate interceptor → CatalogService, whose
//	           per-entry conversion refuses the entry
//	read leg   DiscoverResources RPC → catalog snapshot → offer count
//
// The refusal is the service's, not the wire's, so the tests also assert the
// reject log line it writes.

// nulDetail is the refusal detail for a U+0000 found in field. It names the
// field only, never the value, so no caller text is echoed back.
func nulDetail(field string) string {
	return field + " contains the NUL character U+0000, which the catalog cannot store"
}

// nulStruct is an ext document holding one key and one value, for the cases
// that put U+0000 into the metadata document.
func nulStruct(t *testing.T, key, value string) *structpb.Struct {
	t.Helper()
	ext, err := structpb.NewStruct(map[string]any{key: value})
	if err != nil {
		t.Fatalf("build ext: %v", err)
	}
	return ext
}

// assertNULRefusal checks the refusal of one entry that holds U+0000 in field:
// the push answers InvalidArgument under invalid_entry, the message names the
// entry and the field, nothing is stored for the entry, no wire violation is
// attached, and the reject log line carries the same detail as the message.
func assertNULRefusal(t *testing.T, h *pushHarness, uri string, err error, field string) {
	t.Helper()
	rec := assertRegistrationRefusal(t, h, uri, err, service.RejectionReasonInvalidEntry)
	assertNoWireViolation(t, err, "a field with no wire pattern holds U+0000")
	want := rejectionText(uri, service.RejectionReasonInvalidEntry, nulDetail(field))
	if !strings.Contains(err.Error(), want) {
		t.Errorf("refusal %q does not carry %q", err.Error(), want)
	}
	assertRejectDetail(t, rec, nulDetail(field))
}

// TestPushResources_RefusesAnEntryWhoseTextHoldsNUL pushes one entry per case,
// each with U+0000 in a different place. Without the check, each case fails a
// different storage path: a text column; the resource key, which the
// URI-ownership read uses before any write; a string inside the terms
// document; and a value and a key inside the metadata document. A check that
// read map values but not map keys would pass every case but the last.
func TestPushResources_RefusesAnEntryWhoseTextHoldsNUL(t *testing.T) {
	h := newPushHarness(t)
	const callerID = "caller.example"
	client := setupTermContributor(t, h, callerID)

	for _, tc := range []struct {
		name   string
		path   string
		field  string
		mutate func(t *testing.T, e *forav1.ResourceEntry)
	}{
		{"a text column", "/nul/title", "title", func(_ *testing.T, e *forav1.ResourceEntry) {
			e.Title = proto.String("Draft\x00notes")
		}},
		{"the resource key", "/nul/content-id", "content_id", func(_ *testing.T, e *forav1.ResourceEntry) {
			e.ContentId = proto.String("article\x0042")
		}},
		{"a term scope", "/nul/term-scope", "terms[0].scopes[0]", func(_ *testing.T, e *forav1.ResourceEntry) {
			e.Terms[0].Scopes = []string{"tier:premium\x00"}
		}},
		{"a metadata value", "/nul/ext-value", "ext", func(t *testing.T, e *forav1.ResourceEntry) {
			e.Ext = nulStruct(t, "desk", "sci\x00ence")
		}},
		{"a metadata key", "/nul/ext-key", "ext", func(t *testing.T, e *forav1.ResourceEntry) {
			e.Ext = nulStruct(t, "desk\x00", "science")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := hostEntry(h.publisherDom, tc.path)
			tc.mutate(t, entry)
			assertNULRefusal(t, h, catalogURIOf(entry), pushVerdict(h, client, callerID, entry), tc.field)
		})
	}
}

// TestPushResources_NULEntryVoidsItsValidSibling pins that the refusal keeps
// the push all-or-nothing. A valid entry pushed together with an entry that
// holds U+0000 is not stored either, and the same valid entry is accepted once
// it is pushed alone, which also shows the zero-offer probe means refused.
func TestPushResources_NULEntryVoidsItsValidSibling(t *testing.T) {
	h := newPushHarness(t)
	const callerID = "caller.example"
	client := setupTermContributor(t, h, callerID)

	sibling := hostEntry(h.publisherDom, "/sibling/valid")
	bad := hostEntry(h.publisherDom, "/nul/title")
	bad.Title = proto.String("Draft\x00notes")

	err := pushVerdict(h, client, callerID, sibling, bad)
	assertNULRefusal(t, h, catalogURIOf(bad), err, "title")
	assertOfferCount(t, h, catalogURIOf(sibling), 0)

	pushEntries(t, h, client, callerID, sibling)
	assertOfferCount(t, h, catalogURIOf(sibling), 1)
}

// TestPushResources_StoresATitleWithOtherControlCharacters pins where the check
// stops: only U+0000 is refused. Other control characters are stored as sent
// and come back unchanged on the offer.
//
// Round trip: PushResources RPC → CatalogService → repository → PostgreSQL →
// catalog snapshot → DiscoverResources RPC.
func TestPushResources_StoresATitleWithOtherControlCharacters(t *testing.T) {
	h := newPushHarness(t)
	const callerID = "caller.example"
	client := setupTermContributor(t, h, callerID)

	const title = "Draft\x01notes\x1f\tend"
	entry := hostEntry(h.publisherDom, "/articles/control-characters")
	entry.Title = proto.String(title)
	pushEntries(t, h, client, callerID, entry)

	if got := singleOffer(t, h, catalogURIOf(entry)).GetTitle(); got != title {
		t.Errorf("offer title = %q, want %q", got, title)
	}
}
