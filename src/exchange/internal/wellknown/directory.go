package wellknown

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/FORA-Protocol/protocol/sdk/go/helpers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown/server"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantkeys"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantmap"
)

// Directory serves the key directory of the seat a request selected: every key
// in the seat's key folder, and no other seat's key. The response is signed by
// each listed key, under the authority the request named.
//
// Each key's validity window starts keyClockSkew before the keys were last
// read and lasts the configured lifetime. The keys are read again with every
// seat-map reread, so the window moves forward without a separate refresher.
type Directory struct {
	keys     tenantkeys.Resolver
	lifetime time.Duration
	cache    *server.SignatureCache
}

// NewDirectory returns the per-seat key directory over keys, publishing each
// key for lifetime. now dates the response signatures; nil is the system
// clock.
func NewDirectory(keys tenantkeys.Resolver, lifetime time.Duration, now func() time.Time) *Directory {
	return &Directory{keys: keys, lifetime: lifetime, cache: server.NewSignatureCache(now, 0)}
}

// RegisterRoutes mounts the directory at its well-known path.
func (d *Directory) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+forawellknown.WBAPath, d.ServeHTTP)
}

// ServeHTTP answers with the selected seat's signed key directory. A seat whose
// keys are not loaded answers 503; nothing is served in their place.
func (d *Directory) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	log := reqctx.FromContext(ctx)
	sel, err := tenantmap.FromContext(ctx)
	if err != nil {
		log.ErrorContext(ctx, "wellknown.directory_no_seat", "err", err)
		http.Error(w, "key directory unavailable", http.StatusInternalServerError)
		return
	}
	set, err := d.keys.For(sel.Tenant.ID)
	if err != nil {
		log.WarnContext(ctx, "wellknown.directory_keys_unavailable", "tenant_id", sel.Tenant.ID, "err", err)
		http.Error(w, "key directory unavailable", http.StatusServiceUnavailable)
		return
	}
	body, signers, err := d.document(set)
	if err == nil {
		err = server.WriteDirectory(w, r, body, signers, d.cache)
	} else {
		http.Error(w, "key directory unavailable", http.StatusInternalServerError)
	}
	if err != nil {
		level := log.ErrorContext
		if errors.Is(err, server.ErrNoAuthority) {
			level = log.WarnContext
		}
		level(ctx, "wellknown.directory_sign_failed", "tenant_id", sel.Tenant.ID, "err", err)
	}
}

// document builds the directory body listing set's public keys, and the
// signers of its response in the same key order.
func (d *Directory) document(set *tenantkeys.Set) ([]byte, []helpers.Signer, error) {
	from := set.LoadedAt()
	pubs := set.PublicKeys()
	keys := make([]*forawellknown.Key, len(pubs))
	for i, pub := range pubs {
		keys[i] = forawellknown.NewKey(pub, from.Add(-keyClockSkew), from.Add(d.lifetime))
	}
	body, err := server.BuildWBA(server.WBAConfig{Keys: server.StaticKeys(keys...)})
	if err != nil {
		return nil, nil, fmt.Errorf("wellknown: build key directory: %w", err)
	}
	signers, err := set.DirectorySigners()
	if err != nil {
		return nil, nil, err
	}
	return body, signers, nil
}
