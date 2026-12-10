//go:build integration

package transport_test

import (
	"crypto/ed25519"
	"fmt"
	"maps"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/FORA-Protocol/protocol/sdk/go/helpers"

	"github.com/google/uuid"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
)

// Each seat signs its offers and delivery URLs with its own key, read from its
// key folder. Every key file in the folder is listed in the seat's key
// directory and accepted at purchase; the seat's ed25519_key_ref names the one
// that signs. These tests serve two seats from one Exchange and drive every
// leg through the public surface: offers come from DiscoverResources, delivery
// URLs from ExecuteTransaction, and the keys they are checked against are the
// ones each seat's key directory publishes, addressed by the seat's hostname.

func TestTenantKeys_TwoTenantsSignWithTheirOwnKeysUnderConcurrentRequests(t *testing.T) {
	r := newKeyRig(t)
	tenantB, siteB := r.addTenantB(t)
	r.registerAt(t, tenantBDomain(), tenantB)
	uriA := r.pushAt(t, harnessExchangeDomain, r.h.tenantID, r.h.siteDomain, "/articles/a")
	uriB := r.pushAt(t, tenantBDomain(), tenantB, siteB, "/articles/b")

	keyA, keyB := r.directoryAt(t, harnessExchangeDomain), r.directoryAt(t, tenantBDomain())
	if len(keyA) != 1 || len(keyB) != 1 || keyA[0].Equal(keyB[0]) {
		t.Fatalf("directories list %d and %d keys, want one each, different", len(keyA), len(keyB))
	}

	const perTenant = 5
	tenants := []keyedBuy{
		{host: harnessExchangeDomain, uri: uriA, own: keyA[0], other: keyB[0]},
		{host: tenantBDomain(), uri: uriB, own: keyB[0], other: keyA[0]},
	}
	buys := make([]keyedBuy, 0, 2*perTenant)
	for range perTenant {
		buys = append(buys, tenants...)
	}
	// Both seats are asked at the same time: first for offers, then to sell
	// them. The requests are signed between the two rounds, on the test
	// goroutine, because signing may stop the test.
	concurrently(t, buys, func(b *keyedBuy) error {
		offer, err := r.offerAt(t, b.host, b.uri)
		if err != nil || offer == nil {
			return fmt.Errorf("discover at %s: %w", b.host, err)
		}
		b.offer = offer
		return checkOffer(b.host, offer, b.own, b.other)
	})
	for i := range buys {
		buys[i].req = claimedItemRequest(t, r.callerAt(buys[i].host), "tx-"+uuid.NewString(), buys[i].offer)
	}
	concurrently(t, buys, func(b *keyedBuy) error {
		resp, err := r.callerAt(b.host).client.ExecuteTransaction(r.h.ctx, connect.NewRequest(b.req))
		if err != nil {
			return fmt.Errorf("execute at %s: %w", b.host, err)
		}
		return checkURL(b.host, resp, b.own, b.other)
	})
}

// keyedBuy is one purchase in the concurrent test: where it is made, the key
// its offer and URL must verify with, and the other seat's key they must not.
type keyedBuy struct {
	host, uri  string
	own, other ed25519.PublicKey
	offer      *forav1.Offer
	req        *forav1.TransactionRequest
}

// concurrently runs step for every buy at once and reports each error.
func concurrently(t *testing.T, buys []keyedBuy, step func(*keyedBuy) error) {
	t.Helper()
	errs := make([]error, len(buys))
	var wg sync.WaitGroup
	for i := range buys {
		wg.Go(func() { errs[i] = step(&buys[i]) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

// checkOffer reports whether offer from host verifies with own and not with
// other.
func checkOffer(host string, offer *forav1.Offer, own, other ed25519.PublicKey) error {
	if !signedBy(offer, own) || signedBy(offer, other) {
		return fmt.Errorf("offer at %s is not signed by its own seat's key alone", host)
	}
	return nil
}

// checkURL reports whether the delivery URL resp carries verifies with own and
// not with other.
func checkURL(host string, resp *connect.Response[forav1.TransactionResponse], own, other ed25519.PublicKey) error {
	items := resp.Msg.GetItems()
	if len(items) != 1 || items[0].GetRetrievalEndpoint() == "" {
		return fmt.Errorf("purchase at %s returned no delivery URL: %v", host, resp.Msg)
	}
	url := items[0].GetRetrievalEndpoint()
	if _, err := helpers.VerifyURLEd25519(url, own, time.Now()); err != nil {
		return fmt.Errorf("delivery URL at %s does not verify with its seat's key: %w", host, err)
	}
	if _, err := helpers.VerifyURLEd25519(url, other, time.Now()); err == nil {
		return fmt.Errorf("delivery URL at %s verifies with the other seat's key", host)
	}
	return nil
}

// buyChecked buys an offer for uri on the harness seat and checks that its
// delivery URL verifies with own and not with other.
func (r *keyRig) buyChecked(t *testing.T, uri string, own, other ed25519.PublicKey) {
	t.Helper()
	resp, err := r.execute(t, mustOffer(t, r, uri))
	if err != nil {
		t.Fatalf("buy %s: %v", uri, err)
	}
	if err := checkURL(harnessExchangeDomain, resp, own, other); err != nil {
		t.Fatal(err)
	}
}

func TestTenantKeys_RotationListsTheNextKeyAndKeepsThePreviousWhileItsFileRemains(t *testing.T) {
	r := newKeyRig(t)
	tenantA := r.h.tenantID
	uri := r.pushAt(t, harnessExchangeDomain, tenantA, r.h.siteDomain, "/articles/rotate")
	current := r.directoryAt(t, harnessExchangeDomain)[0]

	// The next key is published before it signs.
	r.addKey(t, tenantA, "a-2")
	r.reread(t)
	listed := r.directoryAt(t, harnessExchangeDomain)
	if len(listed) != 2 {
		t.Fatalf("directory lists %d keys after the next key was added, want 2", len(listed))
	}
	next := listed[1]
	if !listed[0].Equal(current) {
		t.Fatal("the current key left the directory when the next key was added")
	}
	beforeSwitch := mustOffer(t, r, uri)
	keptForLater := mustOffer(t, r, uri)
	if !signedBy(beforeSwitch, current) || signedBy(beforeSwitch, next) {
		t.Fatal("the next key signed before ed25519_key_ref named it")
	}
	r.buyChecked(t, uri, current, next)

	// After the switch and the next reread the next key signs, and an offer
	// the previous key signed is still bought while its file remains.
	r.switchKey(t, tenantA, "a-2")
	r.reread(t)
	if offer := mustOffer(t, r, uri); !signedBy(offer, next) || signedBy(offer, current) {
		t.Fatal("after the switch, offers are not signed by the next key")
	}
	r.buyChecked(t, uri, next, current)
	resp, err := r.execute(t, beforeSwitch)
	if err != nil || resp.Msg.GetItems()[0].GetRetrievalEndpoint() == "" {
		t.Fatalf("an offer signed by the previous key was refused while its file remains: %v %v", err, resp)
	}

	// Once the previous key's file is removed and the keys are reread, its
	// offers are refused and the directory lists only the new key.
	if err := os.Remove(r.keyFile(tenantA, "a-1")); err != nil {
		t.Fatal(err)
	}
	r.reread(t)
	resp, err = r.execute(t, keptForLater)
	assertItemDenied(t, resp, err, forav1.DenialReason_DENIAL_REASON_SIGNATURE_INVALID)
	if listed := r.directoryAt(t, harnessExchangeDomain); len(listed) != 1 || !listed[0].Equal(next) {
		t.Fatalf("directory after the removal lists %d keys, want only the new key", len(listed))
	}
}

func TestTenantKeys_AnOfferSignedByAnotherTenantsKeyIsRefused(t *testing.T) {
	r := newKeyRig(t)
	tenantB, _ := r.addTenantB(t)
	keyB, err := r.readKey(tenantB, "b-1")
	if err != nil {
		t.Fatal(err)
	}
	uri := r.pushAt(t, harnessExchangeDomain, r.h.tenantID, r.h.siteDomain, "/articles/foreign-key")
	// The offer names seat A and its resource, so only the key decides.
	offer := mustOffer(t, r, uri)
	if offer.Signature, err = helpers.SignOffer(keyB, offer); err != nil {
		t.Fatal(err)
	}
	resp, err := r.execute(t, offer)
	assertItemDenied(t, resp, err, forav1.DenialReason_DENIAL_REASON_SIGNATURE_INVALID)
}

func TestTenantKeys_AMissingOrUnreadableKeyMakesOnlyThatTenantUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		damage func(t *testing.T, path string)
	}{
		// The signing key's file is gone.
		{"missing", func(t *testing.T, signing string) {
			if err := os.Remove(signing); err != nil {
				t.Fatal(err)
			}
		}},
		// The signing key's file is intact, but another file in the folder is
		// not a key: no key is skipped, so the seat is still unusable.
		{"unreadable", func(t *testing.T, signing string) {
			if err := os.WriteFile(signing+"-next", []byte("not a key"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newKeyRig(t)
			tenantB, siteB := r.addTenantB(t)
			uriA := r.pushAt(t, harnessExchangeDomain, r.h.tenantID, r.h.siteDomain, "/articles/a")
			uriB := r.pushAt(t, tenantBDomain(), tenantB, siteB, "/articles/b")

			tc.damage(t, r.keyFile(r.h.tenantID, "a-1"))
			left := r.folder(t, r.h.tenantID)
			r.reread(t)

			if _, err := r.offerAt(t, harnessExchangeDomain, uriA); connect.CodeOf(err) != connect.CodeUnavailable {
				t.Fatalf("discover on the seat with a %s key: %v, want Unavailable", tc.name, err)
			}
			if status, _, _ := r.getAt(
				t,
				harnessExchangeDomain,
				forawellknown.WBAPath,
			); status != http.StatusServiceUnavailable {
				t.Fatalf("directory of the seat with a %s key = %d, want 503", tc.name, status)
			}
			if offer, err := r.offerAt(t, tenantBDomain(), uriB); err != nil || offer == nil {
				t.Fatalf("the other seat stopped serving: %v", err)
			}
			if got := r.folder(t, r.h.tenantID); !maps.EqualFunc(got, left, func(a, b []byte) bool {
				return string(a) == string(b)
			}) {
				t.Fatalf("the Exchange changed the key folder: %d files, want the %d left there", len(got), len(left))
			}
		})
	}
}

func mustOffer(t *testing.T, r *keyRig, uri string) *forav1.Offer {
	t.Helper()
	offer, err := r.offerAt(t, harnessExchangeDomain, uri)
	if err != nil || offer == nil {
		t.Fatalf("discover %s: %v", uri, err)
	}
	return offer
}
