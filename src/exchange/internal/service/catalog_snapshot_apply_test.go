package service

import (
	"context"
	"fmt"
	"testing"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	protov2 "google.golang.org/protobuf/proto"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/metadatacodec"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/metadatacodec/metadatacodectest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/termscodec"
)

// catalogRow builds a stored catalog row for uri whose single term is priced at
// rate, so two versions of one resource are told apart by DecodedTerms.
func catalogRow(t testing.TB, resourceID, uri, rate string) repo.CatalogEntry {
	t.Helper()
	terms := []*forav1.LicenseTerm{}
	if rate != "" {
		terms = append(terms, &forav1.LicenseTerm{
			Semantics: forav1.TermSemantics_TERM_SEMANTICS_ENUMERATED,
			Pricing: &forav1.Pricing{
				Model: forav1.PricingModel_PRICING_MODEL_PER_UNIT, Rate: rate, Currency: "EUR",
			},
		})
	}
	raw, err := termscodec.Marshal(terms)
	if err != nil {
		t.Fatalf("marshal terms: %v", err)
	}
	return repo.CatalogEntry{
		ResourceID: resourceID, TenantID: "t1", URI: uri, URIPrefix: uri,
		TermsJSON: raw, ResourceOwnerID: "owner", Domain: "pub.example",
	}
}

func withMetadata(t *testing.T, row repo.CatalogEntry) repo.CatalogEntry {
	t.Helper()
	raw, err := metadatacodec.Marshal(metadatacodectest.FullEntry(t))
	if err != nil {
		t.Fatalf("marshal metadata: %v", err)
	}
	row.MetadataJSON = raw
	return row
}

const pub = "https://pub.example"

// probe is a URI a test reads and the resource whose stored prefix is the
// longest one it starts with; an empty resource means no stored prefix matches.
type probe struct{ uri, resource string }

// assertLookups fails when snap's longest-prefix lookup of any probe returns
// another resource than the probe expects. It checks Lookup against fixed
// answers, which assertSameAnswers cannot: both its sides call the same Lookup.
func assertLookups(t *testing.T, snap *CatalogSnapshot, probes []probe) {
	t.Helper()
	for _, p := range probes {
		entry, verdict := snap.Lookup("t1", p.uri)
		if p.resource == "" && verdict != LookupMiss {
			t.Errorf("Lookup(%s) = %q, want a miss", p.uri, entry.ResourceID)
		}
		if p.resource != "" && (verdict != LookupHitPublic || entry.ResourceID != p.resource) {
			t.Errorf("Lookup(%s) = %q/%v, want resource %q", p.uri, entry.ResourceID, verdict, p.resource)
		}
	}
}

// assertSameAnswers fails when the two snapshots answer any read differently
// for any of the probe URIs: the longest-prefix lookup, the exact execute-time
// binding, and the per-resource caches the discovery path reads.
func assertSameAnswers(t *testing.T, got, want *CatalogSnapshot, probes []probe) {
	t.Helper()
	if got.Len() != want.Len() {
		t.Errorf("Len = %d, want %d", got.Len(), want.Len())
	}
	for _, p := range probes {
		uri := p.uri
		gotEntry, gotVerdict := got.Lookup("t1", uri)
		wantEntry, wantVerdict := want.Lookup("t1", uri)
		if gotVerdict != wantVerdict || gotEntry.ResourceID != wantEntry.ResourceID || gotEntry.URI != wantEntry.URI {
			t.Errorf("Lookup(%s) = %q/%v, want %q/%v", uri, gotEntry.ResourceID, gotVerdict, wantEntry.ResourceID, wantVerdict)
		}
		gotExact, gotOK := got.ByURI("t1", uri)
		wantExact, wantOK := want.ByURI("t1", uri)
		if gotOK != wantOK || gotExact.ResourceID != wantExact.ResourceID {
			t.Errorf("ByURI(%s) = %q/%v, want %q/%v", uri, gotExact.ResourceID, gotOK, wantExact.ResourceID, wantOK)
		}
		assertSameCaches(t, got, want, wantEntry.ResourceID)
	}
}

// assertSameCaches fails when the two snapshots hold different decoded terms,
// metadata or rendered profile for resource id.
func assertSameCaches(t *testing.T, got, want *CatalogSnapshot, id string) {
	t.Helper()
	gotTerms, wantTerms := got.DecodedTerms(id), want.DecodedTerms(id)
	if len(gotTerms) != len(wantTerms) {
		t.Errorf("DecodedTerms(%s) has %d terms, want %d", id, len(gotTerms), len(wantTerms))
		return
	}
	for i := range wantTerms {
		if !protov2.Equal(gotTerms[i], wantTerms[i]) {
			t.Errorf("DecodedTerms(%s)[%d] = %v, want %v", id, i, gotTerms[i], wantTerms[i])
		}
	}
	if !protov2.Equal(got.DecodedMetadata(id), want.DecodedMetadata(id)) {
		t.Errorf("DecodedMetadata(%s) differs", id)
	}
	if !protov2.Equal(got.RenderedProfile(id, 0, profileCoMPV1), want.RenderedProfile(id, 0, profileCoMPV1)) {
		t.Errorf("RenderedProfile(%s) differs", id)
	}
}

// TestSnapshotApplyMatchesALoadOfTheFinalRows is the incremental-apply proof:
// a snapshot built by applying push after push answers every read exactly as a
// snapshot loaded in one go from the rows the catalog holds at the end. The
// pushes cover a new resource, a nested prefix, a re-push with changed terms,
// a re-push that adds metadata, and a withdrawal (a re-push with no terms).
func TestSnapshotApplyMatchesALoadOfTheFinalRows(t *testing.T) {
	ctx := context.Background()
	profiles := []string{profileCoMPV1}
	pushes := [][]repo.CatalogEntry{
		{catalogRow(t, "a", pub+"/a", "0.01"), catalogRow(t, "b", pub+"/b", "0.02")},
		{catalogRow(t, "ab", pub+"/a/b", "0.03"), catalogRow(t, "a", pub+"/a", "0.10")},
		{withMetadata(t, catalogRow(t, "b", pub+"/b", "0.02")), catalogRow(t, "ab", pub+"/a/b", "")},
	}
	final := map[string]repo.CatalogEntry{}
	snap := newEmptySnapshot()
	for _, rows := range pushes {
		snap = snap.withRows(ctx, rows, profiles)
		for _, row := range rows {
			final[row.ResourceID] = row
		}
	}
	all := make([]repo.CatalogEntry, 0, len(final))
	for _, row := range final {
		all = append(all, row)
	}
	loaded := newEmptySnapshot().withRows(ctx, all, profiles)

	probes := []probe{
		{pub + "/a", "a"},
		{pub + "/a/b", "ab"},
		{pub + "/a/b/c", "ab"},
		{pub + "/a/x", "a"},
		{pub + "/b", "b"},
		{pub + "/c", ""},
		{"https://other.example/a", ""},
	}
	assertLookups(t, snap, probes)
	assertSameAnswers(t, snap, loaded, probes)
	if got := snap.DecodedTerms("a"); len(got) != 1 || got[0].GetPricing().GetRate() != "0.10" {
		t.Errorf("re-pushed resource a carries %v, want the re-pushed rate 0.10", got)
	}
	if got := snap.DecodedTerms("ab"); len(got) != 0 {
		t.Errorf("withdrawn resource ab carries %d terms, want none", len(got))
	}
	if snap.DecodedMetadata("b") == nil {
		t.Error("resource b lost the metadata its re-push added")
	}
}

// TestSnapshotApplyLeavesThePreviousSnapshotUntouched pins the immutability a
// lock-free reader depends on: a reader still holding the snapshot from before
// a push keeps reading exactly what it read before, however the push changed
// the catalog.
func TestSnapshotApplyLeavesThePreviousSnapshotUntouched(t *testing.T) {
	ctx := context.Background()
	before := newEmptySnapshot().withRows(ctx, []repo.CatalogEntry{catalogRow(t, "a", pub+"/a", "0.01")}, nil)
	after := before.withRows(ctx, []repo.CatalogEntry{
		catalogRow(t, "a", pub+"/a", "0.99"), catalogRow(t, "b", pub+"/b", "0.02"),
	}, nil)

	if got := before.DecodedTerms("a")[0].GetPricing().GetRate(); got != "0.01" {
		t.Errorf("earlier snapshot reads rate %s after a later push, want 0.01", got)
	}
	if _, verdict := before.Lookup("t1", pub+"/b"); verdict != LookupMiss {
		t.Error("earlier snapshot sees a resource pushed after it was taken")
	}
	if before.Len() != 1 || after.Len() != 2 {
		t.Errorf("Len before/after = %d/%d, want 1/2", before.Len(), after.Len())
	}
	if got := after.DecodedTerms("a")[0].GetPricing().GetRate(); got != "0.99" {
		t.Errorf("later snapshot reads rate %s, want 0.99", got)
	}
}

// TestSnapshotApplyDropsTheKeysOfAMovedResource: the database refuses to move
// a resource to another URI, but should a row ever arrive under a new URI for
// a known resource_id, the snapshot must not keep answering for the old one —
// otherwise the old URI would resolve to a resource that no longer lives there.
func TestSnapshotApplyDropsTheKeysOfAMovedResource(t *testing.T) {
	ctx := context.Background()
	snap := newEmptySnapshot().withRows(ctx, []repo.CatalogEntry{catalogRow(t, "a", pub+"/old", "0.01")}, nil)
	snap = snap.withRows(ctx, []repo.CatalogEntry{catalogRow(t, "a", pub+"/new", "0.01")}, nil)

	if _, verdict := snap.Lookup("t1", pub+"/old"); verdict != LookupMiss {
		t.Error("Lookup still resolves the URI the resource moved away from")
	}
	if _, ok := snap.ByURI("t1", pub+"/old"); ok {
		t.Error("ByURI still binds the URI the resource moved away from")
	}
	if entry, ok := snap.ByURI("t1", pub+"/new"); !ok || entry.ResourceID != "a" {
		t.Errorf("ByURI(new) = %q/%v, want a/true", entry.ResourceID, ok)
	}
	if snap.Len() != 1 {
		t.Errorf("Len = %d, want 1", snap.Len())
	}
}

// TestSnapshotAccessorsAreNilSafe: every read on a nil snapshot answers
// "nothing there" rather than panicking.
func TestSnapshotAccessorsAreNilSafe(t *testing.T) {
	var snap *CatalogSnapshot
	if _, verdict := snap.Lookup("t1", pub+"/a"); verdict != LookupMiss {
		t.Error("nil snapshot Lookup did not miss")
	}
	if _, ok := snap.ByURI("t1", pub+"/a"); ok {
		t.Error("nil snapshot ByURI found an entry")
	}
	if snap.DecodedTerms("a") != nil || snap.DecodedMetadata("a") != nil ||
		snap.RenderedProfile("a", 0, profileCoMPV1) != nil {
		t.Error("nil snapshot returned cached data")
	}
	if snap.Len() != 0 {
		t.Error("nil snapshot has a length")
	}
}

// benchCatalogSizes are the catalog sizes the snapshot benchmarks run at.
var benchCatalogSizes = []int{10_000, 100_000}

func benchRows(b *testing.B, size int) []repo.CatalogEntry {
	b.Helper()
	rows := make([]repo.CatalogEntry, size)
	for i := range rows {
		rows[i] = catalogRow(b, fmt.Sprintf("r%d", i), fmt.Sprintf("%s/p/%d", pub, i), "0.01")
	}
	return rows
}

// BenchmarkSnapshotLoad measures loading a whole catalog into an empty
// snapshot: what Bootstrap does once, and the in-memory part of what every push
// cost before ADR-031, when each push rebuilt the snapshot from every row.
func BenchmarkSnapshotLoad(b *testing.B) {
	ctx := context.Background()
	for _, size := range benchCatalogSizes {
		rows := benchRows(b, size)
		b.Run(fmt.Sprintf("catalog=%d", size), func(b *testing.B) {
			for b.Loop() {
				_ = newEmptySnapshot().withRows(ctx, rows, []string{profileCoMPV1})
			}
		})
	}
}

// BenchmarkSnapshotApplyOnePush measures one 256-row push applied to catalogs
// of growing size. With incremental apply the cost per push stays flat as the
// catalog grows; the full rebuild it replaces grew linearly with it.
func BenchmarkSnapshotApplyOnePush(b *testing.B) {
	ctx := context.Background()
	for _, size := range benchCatalogSizes {
		base := newEmptySnapshot().withRows(ctx, benchRows(b, size), []string{profileCoMPV1})
		push := make([]repo.CatalogEntry, 256)
		for i := range push {
			push[i] = catalogRow(b, fmt.Sprintf("r%d", i*(size/256)), fmt.Sprintf("%s/p/%d", pub, i*(size/256)), "0.02")
		}
		b.Run(fmt.Sprintf("catalog=%d", size), func(b *testing.B) {
			for b.Loop() {
				_ = base.withRows(ctx, push, []string{profileCoMPV1})
			}
		})
	}
}

// TestSnapshotKeepsSeatsApart: two seats store the same URI under their own
// resource ids. Each seat's lookups return its own row, a third seat's lookups
// return nothing, and a re-push by one seat leaves the other seat's row as it
// was.
func TestSnapshotKeepsSeatsApart(t *testing.T) {
	ctx := context.Background()
	ofSeat := func(tenantID, resourceID, rate string) repo.CatalogEntry {
		row := catalogRow(t, resourceID, pub+"/shared", rate)
		row.TenantID = tenantID
		return row
	}
	snap := newEmptySnapshot().withRows(ctx, []repo.CatalogEntry{
		ofSeat("t1", "t1:shared", "0.01"), ofSeat("t2", "t2:shared", "0.02"),
	}, nil)
	snap = snap.withRows(ctx, []repo.CatalogEntry{ofSeat("t1", "t1:shared", "0.03")}, nil)

	for seat, want := range map[string]string{"t1": "t1:shared", "t2": "t2:shared"} {
		if entry, verdict := snap.Lookup(seat, pub+"/shared/deeper"); verdict != LookupHitPublic || entry.ResourceID != want {
			t.Errorf("Lookup(%s) = %q/%v, want %q", seat, entry.ResourceID, verdict, want)
		}
		if entry, ok := snap.ByURI(seat, pub+"/shared"); !ok || entry.ResourceID != want {
			t.Errorf("ByURI(%s) = %q/%v, want %q", seat, entry.ResourceID, ok, want)
		}
	}
	if _, verdict := snap.Lookup("t3", pub+"/shared"); verdict != LookupMiss {
		t.Error("Lookup found a row for a seat that stores none")
	}
	if _, ok := snap.ByURI("t", pub+"/shared"); ok {
		t.Error("ByURI found a row for a seat whose id is a prefix of another seat's id")
	}
	if got := snap.DecodedTerms("t2:shared")[0].GetPricing().GetRate(); got != "0.02" {
		t.Errorf("seat t2's rate = %s after seat t1's re-push, want 0.02", got)
	}
	if snap.Len() != 2 {
		t.Errorf("Len = %d, want 2", snap.Len())
	}
}
