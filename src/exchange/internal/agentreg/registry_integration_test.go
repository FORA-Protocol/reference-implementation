//go:build integration

package agentreg_test

import (
	"bytes"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/FORA-Protocol/protocol/sdk/go/resolvers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/agentid/agentidtest"
	sharedtestutil "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/agentreg"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// TestRegistry_FetchesTheDirectoryOverHTTPSOnly pins that Gate-1 self-signup
// reads a key directory over https and nothing else. The agent's directory is
// served only over plaintext, at the agent's own host:port, and the registry is
// given a plain client with no rewriter: its fetch goes to https at that
// authority, never reaches the plaintext handler, and registers nothing. Before
// the Web Bot Auth profile a deployment scheme setting could move this fetch to
// http; no setting can now.
func TestRegistry_FetchesTheDirectoryOverHTTPSOnly(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	agents := newTestAgentRepo(t)
	ctx := t.Context()

	pub := mustEd25519(t)
	origin := newFixtureOrigin(t, "placeholder", nil)
	originURL, err := url.Parse(origin.server.URL)
	if err != nil {
		t.Fatalf("parse origin url: %v", err)
	}
	agentID := originURL.Host // 127.0.0.1:PORT, served over plaintext only
	origin.setKeys(agentID, []fixtureKey{{
		kid: "k1", pub: pub,
		validFrom:  now.Add(-time.Hour),
		validUntil: now.Add(24 * time.Hour),
	}})

	reg := agentreg.New(agentreg.Config{
		Repo:  agents,
		HTTP:  &http.Client{},
		Clock: &fixedClock{now: now},
	})
	err = reg.RegisterFromDirectory(ctx, agentID, agentID)
	if !errors.Is(err, resolvers.ErrDirectoryUnavailable) || agentreg.IsCallerFault(err) {
		t.Fatalf("a plaintext-only directory: want a transient read failure, got %v", err)
	}
	if hits := origin.hitCount(); hits != 0 {
		t.Fatalf("the plaintext directory was read %d times; a key directory is fetched over https only", hits)
	}
	requireNoAgentRow(t, ctx, agents, agentID, "the directory is not served over https")
}

func TestRegistry_HappyPath(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	reg, agents, rw := setupRegistry(t, &fixedClock{now: now})
	ctx := t.Context()

	pub := mustEd25519(t)
	agentID := "agent.fixture.test"
	origin := newFixtureOrigin(t, agentID, []fixtureKey{{
		kid: "k1", pub: pub,
		validFrom:  now.Add(-time.Hour),
		validUntil: now.Add(24 * time.Hour),
	}})
	rw.set(agentID, origin.server.URL)

	if err := reg.RegisterFromDirectory(ctx, agentID, agentID); err != nil {
		t.Fatalf("register: %v", err)
	}
	got, err := reg.LookupPublicKey(ctx, agentID)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if !pub.Equal(got) {
		t.Fatalf("lookup key mismatch")
	}

	// Read through the repository, the documented fallback: no RPC or route reads
	// an agent row's discovery URL back.
	row, err := agents.ByID(ctx, agentID)
	if err != nil {
		t.Fatalf("ByID: %v", err)
	}
	// The stored discovery_url is the identity-anchored discovery URL derived from
	// agent_id, not whatever the caller passed. The repository reads a NULL column
	// as "", so matching this non-empty value also shows the column is set.
	const wantURL = "https://agent.fixture.test/.well-known/http-message-signatures-directory"
	if row.DiscoveryURL != wantURL {
		t.Fatalf("discovery_url = %q, want %q", row.DiscoveryURL, wantURL)
	}
}

// TestRegistry_DiscoveryURLNamingNoHostRefused covers the arm of the anchoring
// check that the rest of the suite cannot reach. Every other call here passes
// either identical arguments — which makes the agent_id arm fire first — or a
// discovery_url that is a perfectly good host on the wrong domain, which is a
// mismatch rather than a non-host.
//
// Without it, the discovery_url arm is proven only by a handler test that feeds
// the sentinel to a stub registry: that shows the handler renders the sentinel,
// not that the registry produces it. Revert this arm to ErrMalformedDirectory and
// the whole suite still passes, while the endpoint goes back to blaming a
// manifest that was never fetched — the wrong diagnosis the split exists to end.
func TestRegistry_DiscoveryURLNamingNoHostRefused(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	reg, agents, _ := setupRegistry(t, &fixedClock{now: now})
	ctx := t.Context()

	const agentID = "agent.fixture.test"
	for _, badURL := range []string{
		`agent2="https://agent.fixture.test"`, // the sf-dictionary form
		"//agent.fixture.test",                // authority parses empty
		"https://",                            // scheme, no host
	} {
		t.Run(badURL, func(t *testing.T) {
			err := reg.RegisterFromDirectory(ctx, agentID, badURL)
			if !errors.Is(err, agentreg.ErrNotAHost) {
				t.Fatalf("RegisterFromDirectory(%q, %q) = %v; want ErrNotAHost — nothing was "+
					"fetched, so blaming the manifest would send the caller to inspect a "+
					"document that was never retrieved", agentID, badURL, err)
			}
			if errors.Is(err, agentreg.ErrMalformedDirectory) {
				t.Errorf("refusal also matches ErrMalformedDirectory; the split is what "+
					"gives this fault its own diagnosis (err=%v)", err)
			}
			requireNoAgentRow(t, ctx, agents, agentID, "the registration was refused")
		})
	}
}

func TestRegistry_DiscoveryURLNotAnchored(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	reg, agents, rw := setupRegistry(t, &fixedClock{now: now})
	ctx := t.Context()

	// An attacker-controlled origin self-asserts domain == victim agent_id.
	pub := mustEd25519(t)
	const victimID = "agent.fixture.test"
	origin := newFixtureOrigin(t, victimID, []fixtureKey{{
		kid: "k1", pub: pub,
		validFrom:  now.Add(-time.Hour),
		validUntil: now.Add(24 * time.Hour),
	}})
	rw.set("attacker.example", origin.server.URL)

	// Registering victimID against a discovery_url hosted by attacker.example must
	// be refused before any fetch — discovery is anchored to agent_id (ADR-009).
	err := reg.RegisterFromDirectory(ctx, victimID, "https://attacker.example/.well-known/fora.json")
	if !errors.Is(err, agentreg.ErrAgentIDMismatch) {
		t.Fatalf("want ErrAgentIDMismatch for unanchored discovery_url, got %v", err)
	}
	requireNoAgentRow(t, ctx, agents, victimID, "the discovery host is not anchored to it")
}

// NOTE: the former TestRegistry_AgentIDMismatch is intentionally removed. After
// the WBA split the directory carries only keys — no self-asserted domain — so a
// "manifest body claims a different domain" mismatch cannot occur. The fetch
// LOCATION is the sole anchor: RegisterFromDirectory fetches the WBA directory
// from agent_id's own well-known path (guarded by requireAnchoredHost, covered by
// TestRegistry_DiscoveryURLNotAnchored), and pins whatever currently-valid key it
// publishes there.

func TestRegistry_MultipleKeysPicksCurrent(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	reg, _, rw := setupRegistry(t, &fixedClock{now: now})
	ctx := t.Context()

	oldPub := mustEd25519(t)
	currentPub := mustEd25519(t)
	futurePub := mustEd25519(t)
	agentID := "agent.rotate.test"

	origin := newFixtureOrigin(t, agentID, []fixtureKey{
		{
			kid: "old", pub: oldPub,
			validFrom:  now.Add(-72 * time.Hour),
			validUntil: now.Add(-1 * time.Hour),
		},
		{
			kid: "current", pub: currentPub,
			validFrom:  now.Add(-1 * time.Hour),
			validUntil: now.Add(24 * time.Hour),
		},
		{
			kid: "future", pub: futurePub,
			validFrom:  now.Add(24 * time.Hour),
			validUntil: now.Add(48 * time.Hour),
		},
	})
	rw.set(agentID, origin.server.URL)

	if err := reg.RegisterFromDirectory(ctx, agentID, agentID); err != nil {
		t.Fatalf("register: %v", err)
	}
	got, err := reg.LookupPublicKey(ctx, agentID)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if !currentPub.Equal(got) {
		t.Fatalf("wrong key selected; want current key")
	}
}

// TestRegistry_StoresCanonicalIdentity pins what the agents table is keyed on. A
// caller spells its own identity however it likes — a signed Signature-Agent
// header on one path, an unverified caller_id on another — and keying the column
// on that text gave one host a row per spelling, each with its own TOFU key pin
// and, downstream, its own billing ref. Registration must therefore store the
// canonical host, not what the caller typed.
//
// The spelling used here folds on every axis at once, because the axes were closed
// one at a time and the bug stayed reachable through whichever remained.
func TestRegistry_StoresCanonicalIdentity(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	reg, agents, rw := setupRegistry(t, &fixedClock{now: now})
	ctx := t.Context()

	pub := mustEd25519(t)
	const canonical = "agent.spelling.test"
	const asSpelled = "https://Agent.Spelling.Test:0443"
	origin := newFixtureOrigin(t, canonical, []fixtureKey{{
		kid: "k1", pub: pub,
		validFrom:  now.Add(-time.Hour),
		validUntil: now.Add(24 * time.Hour),
	}})
	// Only the canonical host is routed to the origin, so a fetch URL rebuilt from
	// the caller's spelling could not have been served at all.
	rw.set(canonical, origin.server.URL)

	if err := reg.RegisterFromDirectory(ctx, asSpelled, asSpelled); err != nil {
		t.Fatalf("register %q: %v", asSpelled, err)
	}

	// Read back through the production repository interface, not raw sqlc — the
	// documented tier-2 fallback, because the Exchange exposes no RPC that lists or
	// reads an agent row. The assertion is on the returned Agent.ID, which is the
	// COLUMN VALUE the row came back with rather than an echo of the argument;
	// neither this surface nor the package's LookupPublicKey can be asked "is there
	// a row under this exact string", since both canonicalize their own input by
	// design (repo.AgentRepo owns that invariant now).
	stored, err := agents.ByID(ctx, canonical)
	if err != nil {
		t.Fatalf("no row under the canonical host %q: %v", canonical, err)
	}
	if stored.ID != canonical {
		t.Fatalf("stored agent_id = %q; want %q — a row keyed on the caller's spelling is a "+
			"second key pin and a second billing ref", stored.ID, canonical)
	}
	if origin.hitCount() == 0 {
		t.Fatal("the directory was never fetched from the canonical host")
	}

	// Every spelling of the one host resolves to the one registration.
	for _, spelling := range []string{
		canonical,
		asSpelled,
		"AGENT.SPELLING.TEST",
		"http://agent.spelling.test",
		"https://agent.spelling.test.",
		"agent.spelling.test:443",
	} {
		got, err := reg.LookupPublicKey(ctx, spelling)
		if err != nil {
			t.Fatalf("LookupPublicKey(%q): %v — this spelling names the same agent", spelling, err)
		}
		if !pub.Equal(got) {
			t.Errorf("LookupPublicKey(%q) returned a different key; one host must be one registration", spelling)
		}
	}
}

// TestRegistry_UnregistrableIdentityRefused is the negative path for the above: a
// value that names no host must not become a storage key or a fetch target. It is
// reported as ErrNotAHost — its own sentinel precisely so it is not confused with
// ErrAgentIDMismatch, which means two hosts disagreed after a fetch that did
// happen. IsCallerFault classifies it as a permanent caller fault, so every call
// site maps it to the unauthenticated answer it already gives an unregistrable
// identity.
func TestRegistry_UnregistrableIdentityRefused(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	reg, agents, _ := setupRegistry(t, &fixedClock{now: now})
	ctx := t.Context()

	// The shared corpus (internal/agentid/agentidtest): one list, so this layer and
	// the rule that produces the refusal cannot drift apart.
	for _, tc := range agentidtest.NonHostValues() {
		bad := tc.Value
		t.Run(tc.Name, func(t *testing.T) {
			err := reg.RefreshDirectoryKey(ctx, bad)
			if !errors.Is(err, agentreg.ErrNotAHost) {
				t.Fatalf("RefreshDirectoryKey(%q) = %v; want ErrNotAHost", bad, err)
			}
			if !agentreg.IsCallerFault(err) {
				t.Errorf("RefreshDirectoryKey(%q) is not classified a caller fault, so the "+
					"call sites would answer it as a retryable outage", bad)
			}
			// The repository refuses the value outright, which is a stronger
			// statement than "no row matched": the only writer of this column
			// cannot be made to key a row on it.
			if _, err := agents.ByID(ctx, bad); !errors.Is(err, repo.ErrAgentIDNotAHost) {
				t.Errorf("the agents repo accepted %q as a key (err=%v)", bad, err)
			}
		})
	}
}

// The stored row is read through the repository, the documented fallback: no
// RPC or route reads an agent row's key bytes or first-registration time back.
func TestRegistry_UpsertIdempotentAndKeyReplace(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	reg, agents, rw := setupRegistry(t, &fixedClock{now: now})
	ctx := t.Context()

	pubV1 := mustEd25519(t)
	agentID := "agent.idem.test"
	origin := newFixtureOrigin(t, agentID, []fixtureKey{{
		kid: "v1", pub: pubV1,
		validFrom:  now.Add(-time.Hour),
		validUntil: now.Add(24 * time.Hour),
	}})
	rw.set(agentID, origin.server.URL)

	if err := reg.RegisterFromDirectory(ctx, agentID, agentID); err != nil {
		t.Fatalf("register1: %v", err)
	}
	row1, err := agents.ByID(ctx, agentID)
	if err != nil {
		t.Fatalf("ByID1: %v", err)
	}

	if err := reg.RegisterFromDirectory(ctx, agentID, agentID); err != nil {
		t.Fatalf("register2: %v", err)
	}
	row2, err := agents.ByID(ctx, agentID)
	if err != nil {
		t.Fatalf("ByID2: %v", err)
	}
	if !bytes.Equal(row1.PublicKey, row2.PublicKey) {
		t.Fatalf("idempotent upsert mutated key bytes")
	}
	if !row1.RegisteredAt.Equal(row2.RegisteredAt) {
		t.Fatalf("registered_at changed across idempotent upserts: %v -> %v",
			row1.RegisteredAt, row2.RegisteredAt)
	}

	pubV2 := mustEd25519(t)
	origin.setKeys(agentID, []fixtureKey{{
		kid: "v2", pub: pubV2,
		validFrom:  now.Add(-time.Hour),
		validUntil: now.Add(24 * time.Hour),
	}})
	if err := reg.RegisterFromDirectory(ctx, agentID, agentID); err != nil {
		t.Fatalf("register3: %v", err)
	}
	row3, err := agents.ByID(ctx, agentID)
	if err != nil {
		t.Fatalf("ByID3: %v", err)
	}
	if bytes.Equal(row3.PublicKey, row1.PublicKey) {
		t.Fatalf("expected new kid to replace stored key bytes")
	}
	gotPub, err := reg.LookupPublicKey(ctx, agentID)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if !pubV2.Equal(gotPub) {
		t.Fatalf("lookup did not return replacement key")
	}
}

func TestRegistry_LookupUnknown(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	reg, _, _ := setupRegistry(t, &fixedClock{now: now})

	_, err := reg.LookupPublicKey(t.Context(), "agent.nobody.test")
	if !errors.Is(err, agentreg.ErrUnknown) {
		t.Fatalf("want ErrUnknown, got %v", err)
	}
}

// TestRegistry_GuardedClientRefusesLoopback pins that the injected SDK-guarded
// client refuses a caller-steered internal target. agents/register is an
// unauthenticated, caller-controlled (agent_id + discovery_url) fetch path, so
// the composition root injects the SDK-owned guarded client
// (resolvers.NewGuardedClientFromEnv) — never a fail-open http.DefaultClient.
//
// The guard refuses to dial a non-public address at connect time, so pointing a
// registration at a loopback origin fails the read, transiently, and persists no
// agent row. With an unguarded client the same dial would instead
// reach the origin, so this assertion fails closed against a regression.
func TestRegistry_GuardedClientRefusesLoopback(t *testing.T) {
	// The guarded client in its default posture. RegisterFromDirectory always
	// reads the directory over https, which the scheme guard lets through, so the
	// ONLY possible refuser is the dial-time ADDRESS guard.
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	_, agents, _ := setupRegistry(t, &fixedClock{now: now})
	ctx := t.Context()

	// A real loopback listener reserves a 127.0.0.1:port the registry would
	// dial; its served body never matters because the guard blocks the connect.
	origin := newFixtureOrigin(t, "irrelevant.test", nil)
	u, err := url.Parse(origin.server.URL)
	if err != nil {
		t.Fatalf("parse origin url: %v", err)
	}
	loopbackID := u.Host // 127.0.0.1:PORT

	// The SSRF-guarded client is SDK-owned and injected by the composition root;
	// construct it here exactly as production does.
	guarded := resolvers.NewGuardedClientFromEnv()
	reg := agentreg.New(agentreg.Config{
		Repo:  agents,
		HTTP:  guarded,
		Clock: &fixedClock{now: now},
	})
	err = reg.RegisterFromDirectory(ctx, loopbackID, loopbackID)
	if !errors.Is(err, resolvers.ErrDirectoryUnavailable) || agentreg.IsCallerFault(err) {
		t.Fatalf("the SDK-guarded client must refuse a loopback target (a transient read failure); got %v", err)
	}
	// The origin speaks plain http, so an unguarded https dial would fail too, at
	// the TLS handshake. The refusal text is what names the address guard.
	sharedtestutil.AssertAddressGuardRefusal(t, err, origin.server)
	requireNoAgentRow(t, ctx, agents, loopbackID, "the SSRF guard blocked the fetch")
}
