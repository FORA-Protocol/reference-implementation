package repo

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
)

// The provisioning ports create the rows a deployment's operator declares in the
// Exchange's boot fixture (ADR-029): seats, payees, sites and ACTIVE listings.
// Every method creates its row unless the row's key is already stored, and
// returns the row stored under that key with whether this call created it. A
// stored row is never changed, so a boot after the first leaves alone what a
// product surface or an operator has set since. Every method runs in the
// caller's transaction, so a fixture applies whole or not at all.

// NewSeat is a seat to create: a fora.tenants row with both of its policies. A
// struct for the reason NewSite is one: four of its members are strings.
type NewSeat struct {
	TenantID      string
	Domain        string
	Ed25519KeyRef string
	// RSAKeyRef empty stores NULL: the seat signs no CloudFront URL.
	RSAKeyRef                  string
	AllowBrokerRelay           bool
	ActivateNewAgentsByDefault bool
	// Status is the state the seat is created in. A seat the setup command
	// creates starts pending; a seat an operator's boot fixture declares starts
	// active, because it is served from that boot on.
	Status TenantStatus
	// ConsoleHostname empty stores NULL: the seat has no console yet.
	ConsoleHostname string
	// TermsURI, TermsDigest and DefaultAgentCredits nil store NULL: the
	// Exchange's environment setting applies to the seat.
	TermsURI            *string
	TermsDigest         *string
	DefaultAgentCredits []byte
}

// ErrSeatDomainTaken is returned by CreateSeatIfAbsent when another seat already
// holds the declared seat's domain or its console hostname.
var ErrSeatDomainTaken = errors.New("repo: another seat holds the seat's domain or console hostname")

// ErrTenantIDNotLedgerSafe is returned by CreateSeatIfAbsent for a tenant id
// with a colon or whitespace in it, and for an empty tenant id, which this port
// does not check separately. The seat's ledger namespace is its tenant id and a
// colon, and a namespace must be at least one character that is neither a
// colon nor whitespace, then that one colon, so no namespace is a prefix of
// another.
var ErrTenantIDNotLedgerSafe = errors.New("repo: a tenant id must not be empty or contain a colon or whitespace")

// ErrUnknownTenantStatus is returned for a state that is not one of the three
// TenantStatus values; nothing is written.
var ErrUnknownTenantStatus = errors.New("repo: unknown tenant status")

// ErrTenantStatusReasonMissing is returned when a state change carries no
// reason; nothing is written. Every change of a seat's state records why.
var ErrTenantStatusReasonMissing = errors.New("repo: tenant status change has no reason")

// SeatProvisionRepo creates seats. Nothing that serves a request creates one: a
// deployment provisions its seats, and the integration tests arrange theirs
// through this port too.
type SeatProvisionRepo interface {
	// CreateSeatIfAbsent creates seat unless a seat holds its tenant id, its
	// domain or its console hostname. It returns the seat stored under the
	// tenant id, and whether this call created it; a seat stored under the id
	// with another domain comes back too, for the caller to judge.
	// ErrSeatDomainTaken means another seat holds the domain or the console
	// hostname. ErrUnknownTenantStatus means seat.Status is not a seat state.
	// A hostname is held whichever column holds it: another seat's console
	// hostname refuses this seat's domain, and the other way round. The check
	// holds under concurrency, because it runs under the hostnames' locks.
	CreateSeatIfAbsent(ctx context.Context, tx pgx.Tx, seat NewSeat) (Tenant, bool, error)
	// SetTenantStatus moves the seat to status with the operator's reason and
	// records when. It returns rows-affected, so a missing seat is a detectable
	// no-op. ErrUnknownTenantStatus and ErrTenantStatusReasonMissing write
	// nothing.
	SetTenantStatus(ctx context.Context, tx pgx.Tx, tenantID string, status TenantStatus, reason string) (int64, error)
	// SetTenantConsoleHostname sets the hostname of the seat's publisher
	// console; empty clears it. It returns rows-affected. ErrSeatDomainTaken
	// means another seat holds the hostname as its domain or its console
	// hostname, checked under the hostname's lock as CreateSeatIfAbsent checks.
	SetTenantConsoleHostname(ctx context.Context, tx pgx.Tx, tenantID, hostname string) (int64, error)
	// SetTenantEd25519KeyRef names the key in the seat's key folder that signs
	// its offers and delivery URLs. Key rotation switches it once the next key
	// has been published long enough. The Exchange signs with the new key from
	// its next reread of the seat map. It returns rows-affected. An empty ref
	// is refused and writes nothing.
	SetTenantEd25519KeyRef(ctx context.Context, tx pgx.Tx, tenantID, keyRef string) (int64, error)
	// SetTenantLedgerNamespaceIfUnassigned sets the seat's ledger namespace
	// when it is NULL; a namespace already set is left as it is. It returns
	// rows-affected, so 0 means the seat already had one, or is missing.
	SetTenantLedgerNamespaceIfUnassigned(ctx context.Context, tx pgx.Tx, tenantID, namespace string) (int64, error)
}

// NewSeatProvisionRepo returns the seat-creation port. It keeps no querier:
// every call runs in the transaction its caller passes.
func NewSeatProvisionRepo() SeatProvisionRepo { return seatProvisionRepo{} }

type seatProvisionRepo struct{}

func (seatProvisionRepo) CreateSeatIfAbsent(ctx context.Context, tx pgx.Tx, seat NewSeat) (Tenant, bool, error) {
	if !sqlc.ForaTenantStatus(seat.Status).Valid() {
		return Tenant{}, false, fmt.Errorf("%w: %q", ErrUnknownTenantStatus, seat.Status)
	}
	q := sqlc.New(tx)
	if err := claimHostnames(ctx, q, seat.TenantID, seat.Domain, seat.ConsoleHostname); err != nil {
		return Tenant{}, false, err
	}
	row, err := q.CreateTenantIfAbsent(ctx, sqlc.CreateTenantIfAbsentParams{
		TenantID:                   seat.TenantID,
		Domain:                     seat.Domain,
		Ed25519KeyRef:              seat.Ed25519KeyRef,
		RsaKeyRef:                  pgText(seat.RSAKeyRef),
		AllowBrokerRelay:           seat.AllowBrokerRelay,
		ActivateNewAgentsByDefault: seat.ActivateNewAgentsByDefault,
		Status:                     sqlc.ForaTenantStatus(seat.Status),
		ConsoleHostname:            pgText(seat.ConsoleHostname),
		TermsUri:                   pgTextPtr(seat.TermsURI),
		TermsDigest:                pgTextPtr(seat.TermsDigest),
		DefaultAgentCredits:        seat.DefaultAgentCredits,
	})
	if err == nil {
		return tenantFromRow(row), true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.ConstraintName == "tenants_ledger_namespace_check" {
			return Tenant{}, false, fmt.Errorf("%w: %q", ErrTenantIDNotLedgerSafe, seat.TenantID)
		}
		return Tenant{}, false, fmt.Errorf("create seat: %w", err)
	}
	// No row: a seat holds the tenant id or the domain. Reading the id back
	// inside the same transaction tells the two apart.
	stored, err := q.GetTenantByID(ctx, seat.TenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Tenant{}, false, ErrSeatDomainTaken
	}
	if err != nil {
		return Tenant{}, false, fmt.Errorf("read the stored seat back: %w", err)
	}
	return tenantFromRow(stored), false, nil
}

// SuspendSeatSQL is the statement an operator runs by hand to suspend the seat
// tenantID with reason: the change SetTenantStatus makes to the suspended
// status, for a deployment that does not run the seat setup command. It is
// kept beside SetTenantStatus so the two change together. Each value is an SQL
// string literal with its single quotes doubled, the quoting PostgreSQL reads
// with standard_conforming_strings on, its default.
func SuspendSeatSQL(tenantID, reason string) string {
	return "UPDATE fora.tenants SET status = " + sqlLiteral(string(TenantStatusSuspended)) +
		", status_reason = " + sqlLiteral(reason) + ", status_changed_at = now() WHERE tenant_id = " +
		sqlLiteral(tenantID) + ";"
}

// sqlLiteral writes s as an SQL string literal.
func sqlLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func (seatProvisionRepo) SetTenantStatus(
	ctx context.Context, tx pgx.Tx, tenantID string, status TenantStatus, reason string,
) (int64, error) {
	if !sqlc.ForaTenantStatus(status).Valid() {
		return 0, fmt.Errorf("%w: %q", ErrUnknownTenantStatus, status)
	}
	if reason == "" {
		return 0, ErrTenantStatusReasonMissing
	}
	n, err := sqlc.New(tx).SetTenantStatus(ctx, sqlc.SetTenantStatusParams{
		TenantID:     tenantID,
		Status:       sqlc.ForaTenantStatus(status),
		StatusReason: pgText(reason),
	})
	if err != nil {
		return 0, fmt.Errorf("set tenant status: %w", err)
	}
	return n, nil
}

func (seatProvisionRepo) SetTenantConsoleHostname(
	ctx context.Context, tx pgx.Tx, tenantID, hostname string,
) (int64, error) {
	q := sqlc.New(tx)
	if err := claimHostnames(ctx, q, tenantID, hostname); err != nil {
		return 0, err
	}
	n, err := q.SetTenantConsoleHostname(ctx, sqlc.SetTenantConsoleHostnameParams{
		TenantID:        tenantID,
		ConsoleHostname: pgText(hostname),
	})
	if err != nil {
		return 0, fmt.Errorf("set tenant console hostname: %w", err)
	}
	return n, nil
}

// claimHostnames takes the transaction's lock on each non-empty hostname, lower
// cased and in sorted order so two writers never wait on each other in a cycle,
// and then refuses with ErrSeatDomainTaken when a seat other than tenantID holds
// any of them in either column. The locks are held until the transaction ends,
// so a second writer of one of the hostnames reads this one's row once it
// commits.
func claimHostnames(ctx context.Context, q *sqlc.Queries, tenantID string, hostnames ...string) error {
	names := make([]string, 0, len(hostnames))
	for _, h := range hostnames {
		if h != "" {
			names = append(names, strings.ToLower(h))
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) == 0 {
		return nil
	}
	for _, h := range names {
		if err := q.LockTenantHostname(ctx, h); err != nil {
			return fmt.Errorf("lock hostname %q: %w", h, err)
		}
	}
	holders, err := q.TenantsHoldingHostnames(ctx, sqlc.TenantsHoldingHostnamesParams{
		TenantID: tenantID, Hostnames: names,
	})
	if err != nil {
		return fmt.Errorf("read the seats holding %v: %w", names, err)
	}
	if len(holders) > 0 {
		return fmt.Errorf("%w: %v held by %v", ErrSeatDomainTaken, names, holders)
	}
	return nil
}

// ErrTenantKeyRefMissing is returned when a seat's signing key reference is set
// to the empty string.
var ErrTenantKeyRefMissing = errors.New("repo: a seat's signing key reference must not be empty")

func (seatProvisionRepo) SetTenantEd25519KeyRef(
	ctx context.Context, tx pgx.Tx, tenantID, keyRef string,
) (int64, error) {
	if keyRef == "" {
		return 0, ErrTenantKeyRefMissing
	}
	n, err := sqlc.New(tx).SetTenantEd25519KeyRef(ctx, sqlc.SetTenantEd25519KeyRefParams{
		TenantID:      tenantID,
		Ed25519KeyRef: keyRef,
	})
	if err != nil {
		return 0, fmt.Errorf("set tenant ed25519 key ref: %w", err)
	}
	return n, nil
}

// OneTimeStepRepo records the one-time steps the Exchange runs at startup.
type OneTimeStepRepo interface {
	// Record records that the step name has run and reports whether this call
	// recorded it. false means it had run already. It runs in the caller's
	// transaction, so the step and its record commit together.
	Record(ctx context.Context, tx pgx.Tx, name string) (bool, error)
}

// NewOneTimeStepRepo returns the one-time-step port. It keeps no querier:
// every call runs in the transaction its caller passes.
func NewOneTimeStepRepo() OneTimeStepRepo { return oneTimeStepRepo{} }

type oneTimeStepRepo struct{}

func (oneTimeStepRepo) Record(ctx context.Context, tx pgx.Tx, name string) (bool, error) {
	n, err := sqlc.New(tx).RecordOneTimeStep(ctx, name)
	if err != nil {
		return false, fmt.Errorf("record one-time step %q: %w", name, err)
	}
	return n == 1, nil
}

// NewPublisher is a payee to create.
type NewPublisher struct {
	ID          string
	DisplayName string
}

// NewProvisionedSite is a site to create as an operator provisions it. Unlike
// NewSite, which registration fills, it carries the CloudFront key-pair id an
// AWS_CLOUDFRONT_RSA site needs; empty stores NULL.
type NewProvisionedSite struct {
	Domain              string
	PublisherID         string
	SigningScheme       string
	CDN                 string
	CloudFrontKeyPairID string
}

// NewActiveListing is a listing to create ACTIVE, with the terms it sells under.
// A nil ContentPathScope offers the whole site, as an empty one does.
type NewActiveListing struct {
	TenantID         string
	Domain           string
	ContentPathScope []string
	Terms            []byte
}

// SiteProvisionRepo creates a payee, its sites and their listings as an operator
// declares them. The registration ports refuse a duplicate, and refuse a state
// for a new listing, on purpose: registration mints its ids and proves each
// listing with a manifest. So this is a separate port, which only the boot
// fixture's service holds.
type SiteProvisionRepo interface {
	CreatePublisherIfAbsent(ctx context.Context, tx pgx.Tx, p NewPublisher) (Publisher, bool, error)
	// CreateSiteIfAbsent returns the stored site whichever payee owns it; the
	// caller refuses one owned by another payee.
	CreateSiteIfAbsent(ctx context.Context, tx pgx.Tx, s NewProvisionedSite) (PublisherDomain, bool, error)
	// CreateActiveListingIfAbsent returns the stored listing in whatever state it
	// is in; a PENDING_MANIFEST listing stays pending.
	CreateActiveListingIfAbsent(
		ctx context.Context, tx pgx.Tx, l NewActiveListing,
	) (PublisherDomainListing, bool, error)
}

// NewSiteProvisionRepo returns the site-provisioning port. It keeps no querier:
// every method runs in the transaction its caller passes.
func NewSiteProvisionRepo() SiteProvisionRepo { return siteProvisionRepo{} }

type siteProvisionRepo struct{}

func (siteProvisionRepo) CreatePublisherIfAbsent(
	ctx context.Context, tx pgx.Tx, p NewPublisher,
) (Publisher, bool, error) {
	q := sqlc.New(tx)
	row, err := q.CreatePublisherIfAbsent(ctx, sqlc.CreatePublisherIfAbsentParams{
		PublisherID: p.ID,
		DisplayName: p.DisplayName,
	})
	if err == nil {
		return publisherFromRow(row), true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Publisher{}, false, fmt.Errorf("create publisher: %w", err)
	}
	stored, err := q.GetPublisher(ctx, p.ID)
	if err != nil {
		return Publisher{}, false, fmt.Errorf("read the stored publisher back: %w", err)
	}
	return publisherFromRow(stored), false, nil
}

func (siteProvisionRepo) CreateSiteIfAbsent(
	ctx context.Context, tx pgx.Tx, s NewProvisionedSite,
) (PublisherDomain, bool, error) {
	q := sqlc.New(tx)
	row, err := q.CreatePublisherDomainIfAbsent(ctx, sqlc.CreatePublisherDomainIfAbsentParams{
		Domain:              s.Domain,
		PublisherID:         s.PublisherID,
		SigningScheme:       sqlc.ForaSigningScheme(s.SigningScheme),
		Cdn:                 s.CDN,
		CloudfrontKeyPairID: pgText(s.CloudFrontKeyPairID),
	})
	if err == nil {
		return publisherDomainFromRow(row), true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return PublisherDomain{}, false, mapInsertErr(err, "create site", nil,
			fkSentinel{"publisher_domains_publisher_fk", ErrPublisherNotFound})
	}
	stored, err := q.GetPublisherDomain(ctx, s.Domain)
	if err != nil {
		return PublisherDomain{}, false, fmt.Errorf("read the stored site back: %w", err)
	}
	return publisherDomainFromRow(stored), false, nil
}

func (siteProvisionRepo) CreateActiveListingIfAbsent(
	ctx context.Context, tx pgx.Tx, l NewActiveListing,
) (PublisherDomainListing, bool, error) {
	q := sqlc.New(tx)
	row, err := q.CreateActivePublisherDomainListingIfAbsent(ctx, sqlc.CreateActivePublisherDomainListingIfAbsentParams{
		TenantID:         l.TenantID,
		Domain:           l.Domain,
		ContentPathScope: listingScope(l.ContentPathScope),
		Terms:            l.Terms,
	})
	if err == nil {
		return listingFromRow(row), true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return PublisherDomainListing{}, false, mapInsertErr(err, "create active listing", nil,
			fkSentinel{"publisher_domain_listings_tenant_fk", ErrTenantNotFound},
			fkSentinel{"publisher_domain_listings_domain_fk", ErrPublisherDomainNotFound})
	}
	stored, err := q.GetPublisherDomainListing(ctx, sqlc.GetPublisherDomainListingParams{
		TenantID: l.TenantID,
		Domain:   l.Domain,
	})
	if err != nil {
		return PublisherDomainListing{}, false, fmt.Errorf("read the stored listing back: %w", err)
	}
	return listingFromRow(stored), false, nil
}

func (seatProvisionRepo) SetTenantLedgerNamespaceIfUnassigned(
	ctx context.Context, tx pgx.Tx, tenantID, namespace string,
) (int64, error) {
	n, err := sqlc.New(tx).SetTenantLedgerNamespaceIfUnassigned(ctx, sqlc.SetTenantLedgerNamespaceIfUnassignedParams{
		TenantID:        tenantID,
		LedgerNamespace: pgtype.Text{String: namespace, Valid: true},
	})
	if err != nil {
		return 0, fmt.Errorf("set tenant ledger namespace: %w", err)
	}
	return n, nil
}
