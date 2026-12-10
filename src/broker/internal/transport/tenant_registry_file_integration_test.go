//go:build integration

package transport_test

// The hosted-tenant registry file (BROKER_SEAT_REGISTRY_FILE), driven through
// BrokerService.ExecuteTransaction and BrokerService.Resolve.
//
// Each test writes the file into a temp directory, runs one refresher pass over
// it, and reads the outcome back through the public RPCs: a tenant the file
// added is routed to, and an entry the pass skipped is not. The registry is
// never read directly. The write leg goes file → refresher → repository →
// database; the read leg goes RPC → service → repository → database, so every
// leg here is a protocol round-trip.

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/registry"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/repo"
)

// tenantFile is a hosted-tenant registry file in a temp directory and the
// refresher that reads it, wired as the composition root wires them.
type tenantFile struct {
	path      string
	refresher *registry.Refresher
	logs      *testutil.LogCapture
	// mtime is the modification time the last write gave the file. Writes set
	// it explicitly, so whether a pass sees a change never depends on the
	// filesystem's timestamp resolution.
	mtime time.Time
}

func newTenantFile(t *testing.T, exchanges *repo.PgxExchangeRepo, endpoints registry.EndpointResolver) *tenantFile {
	t.Helper()
	logs, logger := testutil.NewLogCapture()
	refresher := registry.NewRefresher(exchanges, endpoints, loopbackProbe(), logger, 0)
	return attachTenantFile(t, refresher, exchanges, logs, logger)
}

// attachTenantFile gives refresher a tenant file in a temp directory, read
// through exchanges and logged to logger, whose records logs holds.
func attachTenantFile(
	t *testing.T, refresher *registry.Refresher, exchanges repo.ExchangeRepo,
	logs *testutil.LogCapture, logger *slog.Logger,
) *tenantFile {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tenants.yaml")
	refresher.WithTenantRegistry(registry.NewTenantRegistryFile(path, exchanges, logger))
	return &tenantFile{path: path, refresher: refresher, logs: logs, mtime: time.Now().Truncate(time.Second)}
}

// write replaces the file by rename, as the writer does, with a newer
// modification time than the last write.
func (f *tenantFile) write(t *testing.T, content string) {
	t.Helper()
	f.mtime = f.mtime.Add(time.Second)
	f.writeAt(t, content, f.mtime)
}

// writeKeepingMTime replaces the file's content and leaves its modification
// time as the last write set it.
func (f *tenantFile) writeKeepingMTime(t *testing.T, content string) {
	t.Helper()
	f.writeAt(t, content, f.mtime)
}

func (f *tenantFile) writeAt(t *testing.T, content string, mtime time.Time) {
	t.Helper()
	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		t.Fatalf("write tenant file: %v", err)
	}
	if err := os.Chtimes(tmp, mtime, mtime); err != nil {
		t.Fatalf("set tenant file mtime: %v", err)
	}
	if err := os.Rename(tmp, f.path); err != nil {
		t.Fatalf("rename tenant file: %v", err)
	}
}

// pass runs one refresher pass and fails if the pass did not run: a skipped
// entry or a broken file must never stop the refresher.
func (f *tenantFile) pass(t *testing.T) {
	t.Helper()
	refreshOnce(t, f.refresher, t.Context())
}

// reconciles is how many times a pass read and applied the file.
func (f *tenantFile) reconciles(t *testing.T) int {
	t.Helper()
	return len(f.logs.Records(t, "broker.registry.tenant_file.applied"))
}

// tenantEntry is one exchanges[] item. An empty field is left out of the YAML.
func tenantEntry(id, domain, endpoint, trust string) string {
	s := "  - id: " + id + "\n"
	if domain != "" {
		s += "    domain: " + domain + "\n"
	}
	if endpoint != "" {
		s += "    endpoint: " + endpoint + "\n"
	}
	return s + "    trust_level: " + trust + "\n    supported_profiles: [fora-news-v1]\n    priority: 10\n"
}

func tenantDoc(entries ...string) string {
	doc := "exchanges:\n"
	for _, e := range entries {
		doc += e
	}
	return doc
}

// verifiedTenant is a VERIFIED entry for the Exchange at ex under id.
func verifiedTenant(id string, ex *wireExchange) string {
	return tenantEntry(id, ex.domain, ex.url, repo.TrustLevelVerified)
}

// assertPurchaseRouted buys one offer from ex and fails unless exactly one more
// request reached ex: the Broker admitted the Exchange and sent the purchase.
func assertPurchaseRouted(t *testing.T, env purchaseTestEnv, ex *wireExchange, idem, leg string) {
	t.Helper()
	before := ex.arrivals()
	env.buy(t, env.purchaseRequest(t, idem, line{"offer-1", ex.domain}))
	if got := ex.arrivals(); got != before+1 {
		t.Fatalf("%s: requests at %s went from %d to %d, want one more — the purchase was not routed to it",
			leg, ex.domain, before, got)
	}
}

// assertPurchaseUnregistered fails unless a purchase from ex is refused because
// the Broker has no usable registration for it, with nothing sent.
func assertPurchaseUnregistered(t *testing.T, env purchaseTestEnv, ex *wireExchange, idem string) {
	t.Helper()
	before := ex.arrivals()
	ce := env.refused(t, env.purchaseRequest(t, idem, line{"offer-1", ex.domain}))
	assertNotAdmitted(t, ce, ex.domain, "not a registered exchange")
	if got := ex.arrivals(); got != before {
		t.Errorf("requests at %s went from %d to %d behind a refusal, want none", ex.domain, before, got)
	}
}

// TestTenantRegistryFile_ATenantInTheFileIsRoutedToAfterOnePass is the happy
// path for purchases: an Exchange no registry knows is refused, the file names
// it, and after one pass a purchase is sent to it.
func TestTenantRegistryFile_ATenantInTheFileIsRoutedToAfterOnePass(t *testing.T) {
	env := newPurchaseTestEnv(t)
	file := newTenantFile(t, env.exchangeRepo, env.endpoints)
	tenant := startUnavailableExchange(t)

	file.pass(t) // no file yet: nothing to apply, and the pass still runs
	assertPurchaseUnregistered(t, env, tenant, "tx-before")

	file.write(t, tenantDoc(verifiedTenant("tenant-a", tenant)))
	file.pass(t)

	assertPurchaseRouted(t, env, tenant, "tx-after", "after the pass that read the file")
}

// TestTenantRegistryFile_ATenantInTheFileIsResolvedAfterOnePass is the same
// happy path through Resolve: the publisher names an Exchange the Broker has
// not registered, and after the file names it the resolve is routed there.
func TestTenantRegistryFile_ATenantInTheFileIsResolvedAfterOnePass(t *testing.T) {
	fx := newUnregisteredRoutingFixture(t)
	file := newResolveTenantFile(t, fx)

	before := fx.wire.arrivals()
	resolveCataloged(t, fx)
	if got := fx.wire.arrivals(); got != before {
		t.Fatalf("an unregistered Exchange received %d requests, want none", got-before)
	}

	file.write(t, acmeTenant(fx, repo.TrustLevelVerified))
	file.pass(t)

	file.logs.AssertLoggedOnce(t, "broker.registry.tenant_file.applied", "INFO")
	assertRoutedToExchange(t, fx, "after the pass that read the file")
}

// TestTenantRegistryFile_AFileThatDoesNotParseLeavesRoutingAsItWas pins the
// first tolerant rule: a broken file is logged and changes nothing, and the
// refresher keeps running.
func TestTenantRegistryFile_AFileThatDoesNotParseLeavesRoutingAsItWas(t *testing.T) {
	env := newPurchaseTestEnv(t)
	file := newTenantFile(t, env.exchangeRepo, env.endpoints)
	tenant := startUnavailableExchange(t)
	file.write(t, tenantDoc(verifiedTenant("tenant-a", tenant)))
	file.pass(t)
	assertPurchaseRouted(t, env, tenant, "tx-before", "before the file broke")

	file.write(t, "exchanges: [ {id: tenant-a, trust_level: BLOCKED\n")
	file.pass(t)

	file.logs.AssertLoggedOnce(t, "broker.registry.tenant_file.unreadable", "WARN")
	assertPurchaseRouted(t, env, tenant, "tx-after", "after a file that does not parse")
}

// TestTenantRegistryFile_AnEntryMissingAFieldIsSkippedAndTheRestApply pins the
// second tolerant rule on the same file the strict boot rule refuses. The
// invalid entry comes FIRST, so a pass that stopped at it would apply nothing.
func TestTenantRegistryFile_AnEntryMissingAFieldIsSkippedAndTheRestApply(t *testing.T) {
	env := newPurchaseTestEnv(t)
	file := newTenantFile(t, env.exchangeRepo, env.endpoints)
	broken, good := startUnavailableExchange(t), startUnavailableExchange(t)

	doc := tenantDoc(
		tenantEntry("tenant-broken", broken.domain, "", repo.TrustLevelVerified),
		verifiedTenant("tenant-good", good),
	)
	file.write(t, doc)

	// The strict boot rule still holds for this file: as BROKER_REGISTRY_FILE
	// it would stop the Broker before any entry is applied.
	if _, err := registry.LoadFromReader(strings.NewReader(doc)); err == nil {
		t.Fatal("the strict bootstrap loader accepted an entry without an endpoint")
	}

	file.pass(t)

	rec := file.logs.AssertLoggedOnce(t, "broker.registry.tenant_file.entry_invalid", "WARN")
	if rec["exchange_id"] != "tenant-broken" {
		t.Errorf("entry_invalid names %v, want tenant-broken", rec["exchange_id"])
	}
	assertPurchaseUnregistered(t, env, broken, "tx-broken")
	assertPurchaseRouted(t, env, good, "tx-good", "the valid entry after the invalid one")
}

// TestTenantRegistryFile_ADomainOwnedByAnotherIDIsSkippedAndTheRestApply pins
// the third tolerant rule. The env's Exchange is registered under its own id;
// the file claims its domain under another id, BLOCKED. That upsert fails on
// the domain's unique key, the log names both ids, the owner keeps routing, and
// the entry after the failure still applies.
func TestTenantRegistryFile_ADomainOwnedByAnotherIDIsSkippedAndTheRestApply(t *testing.T) {
	env := newPurchaseTestEnvAt(t, startUnavailableExchange(t), false)
	file := newTenantFile(t, env.exchangeRepo, env.endpoints)
	good := startUnavailableExchange(t)

	file.write(t, tenantDoc(
		tenantEntry("tenant-intruder", env.exchangeDom, env.exchangeURL, repo.TrustLevelBlocked),
		verifiedTenant("tenant-good", good),
	))
	file.pass(t)

	rec := file.logs.AssertLoggedOnce(t, "broker.registry.tenant_file.entry_failed", "WARN")
	if rec["exchange_id"] != "tenant-intruder" || rec["domain_owner_id"] != "mp-"+env.exchangeDom {
		t.Errorf("entry_failed names %v owned by %v, want tenant-intruder owned by mp-%s",
			rec["exchange_id"], rec["domain_owner_id"], env.exchangeDom)
	}
	assertPurchaseRouted(t, env, env.exchange, "tx-owner", "the owner of the claimed domain")
	assertPurchaseRouted(t, env, good, "tx-good", "the entry after the failed one")

	// A failed write may not last, so the next pass reads the unchanged file again.
	file.pass(t)
	if n := len(file.logs.Records(t, "broker.registry.tenant_file.entry_failed")); n != 2 {
		t.Errorf("entry_failed logged %d times after a second pass, want 2: the failed entry was not retried", n)
	}
}

// TestTenantRegistryFile_AnIDOfAnotherDomainIsSkippedAndTheOwnerKeepsRouting:
// the env's Exchange is registered under its own id, and the file reuses that id
// for another Exchange's domain, BLOCKED. The upsert would otherwise move the id
// to the new domain and block the owner. The entry is skipped, the owner keeps
// routing, and the other domain stays unregistered.
func TestTenantRegistryFile_AnIDOfAnotherDomainIsSkippedAndTheOwnerKeepsRouting(t *testing.T) {
	env := newPurchaseTestEnvAt(t, startUnavailableExchange(t), false)
	file := newTenantFile(t, env.exchangeRepo, env.endpoints)
	other := startUnavailableExchange(t)

	file.write(t, tenantDoc(tenantEntry("mp-"+env.exchangeDom, other.domain, other.url, repo.TrustLevelBlocked)))
	file.pass(t)

	rec := file.logs.AssertLoggedOnce(t, "broker.registry.tenant_file.entry_failed", "WARN")
	if rec["exchange_id"] != "mp-"+env.exchangeDom {
		t.Errorf("entry_failed names %v, want mp-%s", rec["exchange_id"], env.exchangeDom)
	}
	assertPurchaseRouted(t, env, env.exchange, "tx-owner", "the owner of the reused id")
	assertPurchaseUnregistered(t, env, other, "tx-other")
}

// TestTenantRegistryFile_TheSameContentAgainChangesNothing rewrites the file
// with identical content and a new modification time. The pass reads it again
// and routing stays exactly as it was.
func TestTenantRegistryFile_TheSameContentAgainChangesNothing(t *testing.T) {
	env := newPurchaseTestEnv(t)
	file := newTenantFile(t, env.exchangeRepo, env.endpoints)
	tenant := startUnavailableExchange(t)
	doc := tenantDoc(verifiedTenant("tenant-a", tenant))

	file.write(t, doc)
	file.pass(t)
	file.write(t, doc)
	file.pass(t)

	if n := file.reconciles(t); n != 2 {
		t.Fatalf("the file was applied %d times, want 2 — the rewrite was not read", n)
	}
	if n := len(file.logs.Records(t, "broker.registry.tenant_file.entry_failed")); n != 0 {
		t.Errorf("reapplying the same entry failed %d times, want 0", n)
	}
	assertPurchaseRouted(t, env, tenant, "tx-again", "after the same content was written again")
}

// TestTenantRegistryFile_AnUnchangedModificationTimeIsNotReadAgain changes the
// file's content to BLOCK the tenant and keeps the old modification time. The
// pass must not read it: the tenant is still routed to. Moving the time forward
// then applies the block, which shows the first pass really had a change to miss.
func TestTenantRegistryFile_AnUnchangedModificationTimeIsNotReadAgain(t *testing.T) {
	env := newPurchaseTestEnv(t)
	file := newTenantFile(t, env.exchangeRepo, env.endpoints)
	tenant := startUnavailableExchange(t)
	file.write(t, tenantDoc(verifiedTenant("tenant-a", tenant)))
	file.pass(t)

	blocked := tenantDoc(tenantEntry("tenant-a", tenant.domain, tenant.url, repo.TrustLevelBlocked))
	file.writeKeepingMTime(t, blocked)
	file.pass(t)

	if n := file.reconciles(t); n != 1 {
		t.Errorf("the file was applied %d times, want 1 — an unchanged mtime was read again", n)
	}
	assertPurchaseRouted(t, env, tenant, "tx-same-mtime", "with the modification time unchanged")

	file.write(t, blocked)
	file.pass(t)
	assertPurchaseUnregistered(t, env, tenant, "tx-new-mtime")
}

// TestTenantRegistryFile_AFieldOfTheWrongTypeSkipsOnlyItsEntry gives the first
// entry a priority that is not a number. That entry alone is skipped: the
// valid entry after it still applies.
func TestTenantRegistryFile_AFieldOfTheWrongTypeSkipsOnlyItsEntry(t *testing.T) {
	env := newPurchaseTestEnv(t)
	file := newTenantFile(t, env.exchangeRepo, env.endpoints)
	broken, good := startUnavailableExchange(t), startUnavailableExchange(t)
	wrongType := strings.Replace(verifiedTenant("tenant-broken", broken), "priority: 10", "priority: high", 1)

	file.write(t, tenantDoc(wrongType, verifiedTenant("tenant-good", good)))
	file.pass(t)

	rec := file.logs.AssertLoggedOnce(t, "broker.registry.tenant_file.entry_invalid", "WARN")
	if rec["exchange_id"] != "tenant-broken" {
		t.Errorf("entry_invalid names %v, want tenant-broken", rec["exchange_id"])
	}
	if n := len(file.logs.Records(t, "broker.registry.tenant_file.unreadable")); n != 0 {
		t.Errorf("one bad field made the whole file unreadable (%d records)", n)
	}
	assertPurchaseUnregistered(t, env, broken, "tx-broken")
	assertPurchaseRouted(t, env, good, "tx-good", "the valid entry after the wrong-typed one")
}

// TestTenantRegistryFile_AFailedReadIsRetriedWithoutAnMTimeChange makes the file
// unreadable, then readable again. Changing permissions does not change the
// modification time, so the pass after the repair applies the file only if the
// failed read was not remembered as done.
func TestTenantRegistryFile_AFailedReadIsRetriedWithoutAnMTimeChange(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file whatever its permissions")
	}
	env := newPurchaseTestEnv(t)
	file := newTenantFile(t, env.exchangeRepo, env.endpoints)
	tenant := startUnavailableExchange(t)
	file.write(t, tenantDoc(verifiedTenant("tenant-a", tenant)))

	if err := os.Chmod(file.path, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	file.pass(t)
	file.logs.AssertLoggedOnce(t, "broker.registry.tenant_file.unreadable", "WARN")
	assertPurchaseUnregistered(t, env, tenant, "tx-unreadable")

	if err := os.Chmod(file.path, 0o600); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	file.pass(t)
	if n := file.reconciles(t); n != 1 {
		t.Fatalf("the file was applied %d times after the repair, want 1: the failed read was never retried", n)
	}
	assertPurchaseRouted(t, env, tenant, "tx-repaired", "after the file became readable again")
}
