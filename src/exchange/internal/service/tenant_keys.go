package service

import (
	"context"
	"crypto/rsa"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/exchange"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/signing"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantkeys"
)

// selectedKeys returns the keys of the seat the request selected. A seat that
// is served has keys, because the seat map refuses one whose keys did not load,
// so a miss here means the keys failed to load since the request was admitted.
// The seat is unavailable until they load again, and no other seat's key is
// used in their place.
func (s *ExchangeService) selectedKeys(ctx context.Context) (*tenantkeys.Set, *exchange.Error) {
	tenant, serr := selectedTenant(ctx)
	if serr != nil {
		return nil, serr
	}
	set, err := s.keys.For(tenant.ID)
	if err != nil {
		return nil, exchange.Wrap(exchange.KindUnavailable, err, "the seat's signing keys are not loaded")
	}
	return set, nil
}

// tenantKeyStore is the key store a seat's delivery URL is signed through: the
// seat's own Ed25519 keys, and the deployment's RSA keys by the seat's ref.
type tenantKeyStore struct {
	*tenantkeys.Set
	rsa signing.KeyStore
}

func (k tenantKeyStore) RSA(ref string) (*rsa.PrivateKey, error) { return k.rsa.RSA(ref) }
