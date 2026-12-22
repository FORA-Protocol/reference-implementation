// Package signup owns the developer sign-up act: on a verified upstream sign-in
// whose email address the provider has confirmed, it mints the agent's subdomain,
// key, and card. It sits above custody (keystore) and
// persistence (the account/card stores) and depends on them through narrow ports, so
// its policy is unit-testable with fakes and its wiring is integration-tested through
// the HTTP surface.
package signup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/oidcup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/account"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/directory"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/keystore"
)

// KeyMinter is the subset of the keystore sign-up needs: mint the agent's first key
// and check whether it already holds one, so re-entry is idempotent.
type KeyMinter interface {
	Create(ctx context.Context, subdomain string, w keystore.Window) (keystore.Key, error)
	List(ctx context.Context, subdomain string) ([]keystore.Key, error)
}

// CardWriter persists the agent's Signature Agent Card.
type CardWriter interface {
	Upsert(ctx context.Context, subdomain string, card directory.Card) (directory.Card, error)
}

// Invalidator drops a subdomain's cached documents so a freshly-minted key or card
// shows up at once (same-process fast path; another process picks it up within the
// directory TTL).
type Invalidator interface {
	Invalidate(subdomain string)
}

// AddressAwaiter waits until a new agent's public address serves its key
// directory over https.
type AddressAwaiter interface {
	Await(ctx context.Context, host string) error
}

const (
	defaultKeyLifetime = 365 * 24 * time.Hour
	maxSlugAttempts    = 8
)

// Config wires a Service. Keys/Cards/Developers/Slugs/Invalidator/Addresses/Clock are required;
// KeyLifetime defaults to a year when unset (this service does not run a rotation
// scheduler, so the first key simply carries a long window).
type Config struct {
	Keys        KeyMinter
	Cards       CardWriter
	Developers  account.Store
	Slugs       SlugGen
	Invalidator Invalidator
	Addresses   AddressAwaiter
	Clock       clock.Clock
	BaseDomain  string
	KeyLifetime time.Duration
}

// Service performs developer sign-up: it provisions the agent identity that an
// authenticated developer signs in as.
type Service struct {
	cfg Config
}

// New validates the config and constructs a Service.
func New(cfg Config) (*Service, error) {
	switch {
	case cfg.Keys == nil || cfg.Cards == nil || cfg.Developers == nil:
		return nil, errors.New("signup: Keys, Cards, and Developers are required")
	case cfg.Slugs == nil || cfg.Invalidator == nil || cfg.Clock == nil:
		return nil, errors.New("signup: Slugs, Invalidator, and Clock are required")
	case cfg.Addresses == nil:
		return nil, errors.New("signup: Addresses is required")
	case cfg.BaseDomain == "":
		return nil, errors.New("signup: BaseDomain is required")
	}
	if cfg.KeyLifetime <= 0 {
		cfg.KeyLifetime = defaultKeyLifetime
	}
	return &Service{cfg: cfg}, nil
}

// SignIn provisions (or re-confirms) the agent identity for an authenticated
// developer and returns the subdomain minted for it. It is idempotent: a returning
// developer keeps the same subdomain, and a re-entry after a mid-way crash finishes
// the missing steps. It mirrors the multi-backend, no-tx order the Exchange's
// Register uses — the reserved account row is the durable anchor, then the Vault
// key, then the card; every step is safe to replay.
//
// The last step waits until the agent's address serves its key directory, after
// the cache is invalidated. When the wait fails the error wraps
// ErrAddressUnavailable and the agent is not handed out; a retry replays the
// steps above as no-ops and waits again.
//
// Before any of that, a sign-in whose email address the provider has not
// confirmed is refused with ErrEmailUnverified, and nothing is read or written.
// That holds for a returning developer too: their account, key and card are left
// exactly as they are.
func (s *Service) SignIn(ctx context.Context, claims oidcup.Claims) (string, error) {
	id, err := confirmed(claims)
	if err != nil {
		return "", err
	}
	dev, err := s.resolveOrReserve(ctx, id)
	if err != nil {
		return "", err
	}
	if err := s.ensureKey(ctx, dev.Subdomain); err != nil {
		return "", err
	}
	if err := s.ensureCard(ctx, dev.Subdomain, id); err != nil {
		return "", err
	}
	s.cfg.Invalidator.Invalidate(dev.Subdomain)
	if err := s.cfg.Addresses.Await(ctx, dev.Subdomain); err != nil {
		return "", fmt.Errorf("%w: %w", ErrAddressUnavailable, err)
	}
	return dev.Subdomain, nil
}

// confirmedIdentity is a sign-in whose email address the login provider has
// confirmed. It is the only form of the sign-in identity the steps below accept, so
// none of them can store or publish an address the provider has not vouched for.
// confirmed is the only place one is made.
type confirmedIdentity struct {
	issuer, subject, email, name string
}

// confirmed refuses claims whose email address the provider has not confirmed. An
// absent email_verified claim reads as false (oidcup.Claims), so a provider that
// sends no email claims is refused too. This is the rule the publisher console and
// the Exchange apply to a publisher's address. An empty address the provider marks
// confirmed passes: it publishes no contact.
func confirmed(claims oidcup.Claims) (confirmedIdentity, error) {
	if !claims.EmailVerified {
		return confirmedIdentity{}, ErrEmailUnverified
	}
	return confirmedIdentity{
		issuer:  claims.Issuer,
		subject: claims.Subject,
		email:   claims.Email,
		name:    claims.Name,
	}, nil
}

// resolveOrReserve returns the developer's existing account or reserves a new one.
func (s *Service) resolveOrReserve(ctx context.Context, id confirmedIdentity) (account.Developer, error) {
	dev, err := s.cfg.Developers.BySubject(ctx, id.issuer, id.subject)
	switch {
	case err == nil:
		return dev, nil
	case errors.Is(err, account.ErrNotFound):
		return s.reserve(ctx, id)
	default:
		return account.Developer{}, fmt.Errorf("signup: look up developer: %w", err)
	}
}

// reserve mints subdomains until one is free — or until a concurrent sign-in turns
// out to have already created this identity's account, in which case that row wins.
func (s *Service) reserve(ctx context.Context, id confirmedIdentity) (account.Developer, error) {
	for attempt := 0; attempt < maxSlugAttempts; attempt++ {
		slug, err := s.cfg.Slugs.New()
		if err != nil {
			return account.Developer{}, fmt.Errorf("signup: mint slug: %w", err)
		}
		dev, err := s.cfg.Developers.Reserve(ctx, account.Developer{
			Issuer:    id.issuer,
			Subject:   id.subject,
			Email:     id.email,
			Subdomain: slug + "." + s.cfg.BaseDomain,
		})
		switch {
		case err == nil:
			return dev, nil
		case errors.Is(err, account.ErrSubdomainTaken):
			continue
		case errors.Is(err, account.ErrAlreadyExists):
			return s.cfg.Developers.BySubject(ctx, id.issuer, id.subject)
		default:
			return account.Developer{}, fmt.Errorf("signup: reserve subdomain: %w", err)
		}
	}
	return account.Developer{}, ErrSlugExhausted
}

// ensureKey mints the agent's first signing key when it holds none. A returning
// developer keeps its existing key — sign-up does not rotate here.
func (s *Service) ensureKey(ctx context.Context, subdomain string) error {
	keys, err := s.cfg.Keys.List(ctx, subdomain)
	if err != nil {
		return fmt.Errorf("signup: list keys: %w", err)
	}
	if len(keys) > 0 {
		return nil
	}
	now := s.cfg.Clock.Now()
	if _, err := s.cfg.Keys.Create(ctx, subdomain, keystore.Window{
		NotBefore: now,
		NotAfter:  now.Add(s.cfg.KeyLifetime),
	}); err != nil {
		return fmt.Errorf("signup: create key: %w", err)
	}
	return nil
}

// ensureCard writes the agent's Signature Agent Card from the confirmed sign-in
// identity. Upsert is idempotent, so a returning developer's card is refreshed, not
// duplicated.
func (s *Service) ensureCard(ctx context.Context, subdomain string, id confirmedIdentity) error {
	if _, err := s.cfg.Cards.Upsert(ctx, subdomain, cardFor(subdomain, id)); err != nil {
		return fmt.Errorf("signup: write card: %w", err)
	}
	return nil
}

// cardFor derives the public card from the confirmed sign-in identity. The agent's
// own subdomain is its client_uri; the confirmed email becomes a mailto contact;
// purpose stays empty — sign-up asserts no intended use on the agent's behalf.
func cardFor(subdomain string, id confirmedIdentity) directory.Card {
	card := directory.Card{
		ClientName: displayName(id, subdomain),
		ClientURI:  "https://" + subdomain,
	}
	if id.email != "" {
		card.Contacts = []string{"mailto:" + id.email}
	}
	return card
}

// displayName falls back from the OIDC display name to the email local-part to the
// subdomain, so the card always carries a non-empty client_name.
func displayName(id confirmedIdentity, subdomain string) string {
	if id.name != "" {
		return id.name
	}
	if id.email != "" {
		if at := strings.IndexByte(id.email, '@'); at > 0 {
			return id.email[:at]
		}
		return id.email
	}
	return subdomain
}
