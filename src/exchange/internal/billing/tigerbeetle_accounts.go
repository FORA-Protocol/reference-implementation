package billing

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing/tigerbeetle"
)

// Account lifecycle for TigerBeetleAdapter: business-id → ledger-account-id
// derivation and lazy account creation. The transfer lifecycle (Authorize /
// Record / Release / Refund) lives in tigerbeetle_adapter.go and
// tigerbeetle_settle.go.

// EnsureAgentAccount creates the agent's ledger account on EVERY configured
// currency's ledger for a freshly registered seat account. One agent holds one
// balance per currency, so the Register flow creates them all: a later balance
// read in any configured currency then finds a zero-balance account instead of
// an error, whether or not that currency was ever funded.
//
// Each account id is derived exactly the way the Authorize path derives agent
// accounts — AccountID(PrefixAgent, currency, seatPrefix+ref) — so pay/balance calls
// keyed by the same ref and currency land on the account created here (ADR-021
// D5: the ledger hashes the billing_ref text into its account number and stores
// no text). Idempotency is ledger-native: an identical pre-existing account is
// success, and a failed create leaves nothing behind (each CreateAccounts call
// either lands its account or does not).
func (a *TigerBeetleAdapter) EnsureAgentAccount(ctx context.Context, acct AgentAccount) (err error) {
	defer func() { err = classifyUnavailable(err) }()
	if err := acct.validate(); err != nil {
		return err
	}
	for _, currency := range a.currencies {
		id, idErr := a.accountID(acct.Seat, tigerbeetle.PrefixAgent, currency, acct.BillingRef)
		if idErr != nil {
			return idErr
		}
		if err := a.ensureAccount(ctx, id, a.ledgers[currency], tigerbeetle.CodeAgent, "agent"); err != nil {
			return err
		}
	}
	return nil
}

// ownerAccount is the resource-owner revenue account the settlement credits. An empty
// resource_owner_id is refused with ErrUnknownPayee rather than settled into a shared
// owner:revenue: bucket: ADR-010 amendment A requires every catalog entry to attest its
// owner and forbids a tenant-id fallback. Attestation is enforced upstream at catalog
// push (migration 000018); a row predating that migration must be backfilled before
// settlement, and until then this guard turns a silent mis-settlement into a loud
// refusal.
func (a *TigerBeetleAdapter) ownerAccount(seat Seat, currency, resourceOwnerID string) (tigerbeetle.ID, error) {
	if resourceOwnerID == "" {
		return tigerbeetle.ID{}, ErrUnknownPayee
	}
	return a.accountID(seat, tigerbeetle.PrefixOwner, currency, tigerbeetle.OwnerRevenuePrefix+resourceOwnerID)
}

func (a *TigerBeetleAdapter) ensureAccounts(
	ctx context.Context, ledger uint32, agentAcct, ownerID tigerbeetle.ID,
) error {
	if err := a.ensureAccount(ctx, agentAcct, ledger, tigerbeetle.CodeAgent, "agent"); err != nil {
		return err
	}
	return a.ensureAccount(ctx, ownerID, ledger, tigerbeetle.CodeOwner, "owner")
}

// ensureAccount lazily creates id with the flag policy for its code (agent accounts
// are debit-capped; owner/platform accounts keep history), wrapping any failure with
// the account label. Shared by the agent/owner reservation path and the platform-fee
// settlement path.
func (a *TigerBeetleAdapter) ensureAccount(
	ctx context.Context, id tigerbeetle.ID, ledger uint32, code tigerbeetle.AccountCode, label string,
) error {
	if err := a.tb.EnsureAccount(ctx, id, ledger, code, tigerbeetle.DefaultFlagsForCode(code)); err != nil {
		return fmt.Errorf("billing: ensure %s account: %w", label, err)
	}
	return nil
}

// platformFeeAccount derives the platform commission account id the fee leg
// credits for one seat and one currency: AccountID(PrefixPlatform, currency,
// seatPrefix+platformFeeID). There is one such account per seat and currency —
// commission collected in EUR and commission collected in USD are separate
// money, and so is the commission two seats collect — and both the settlement
// split and the refund reversal derive it from the currency of the transfer they
// are resolving.
func (a *TigerBeetleAdapter) platformFeeAccount(seat Seat, currency string) (tigerbeetle.ID, error) {
	return a.accountID(seat, tigerbeetle.PrefixPlatform, currency, tigerbeetle.PlatformFeeID)
}

// seatPrefix is the text put in front of every business id the adapter hashes
// into an account or transfer id. It is the one place the process prefix and
// the seat's ledger namespace are joined, so no derivation can use the process
// prefix alone.
//
// For a seat whose namespace is empty it is the process prefix alone. With an
// empty process prefix too (the current seat of an upgraded deployment in
// production) the ids are the unsalted ones the ledger already holds. For any
// other seat it is the process prefix, a NUL byte, then the namespace.
//
// The NUL byte keeps the two kinds of input apart. A legacy input is the
// process prefix and a business id, and it never holds a NUL byte: Postgres
// text cannot store one, bash cannot pass one in an argument, and the service
// builds its keys from fixed text. accountID and transferID refuse a business
// id or a key with a NUL byte, and the constructor refuses a process prefix
// with one, so this holds by construction. A namespaced input always holds a
// NUL byte, so it can never equal a legacy input. Without the separator the
// empty namespace with owner "revenue:acme" and the namespace "revenue:" with
// owner "acme" would derive the same owner account.
func (a *TigerBeetleAdapter) seatPrefix(seat Seat) string {
	return tigerbeetle.Scope(a.idNS, seat.LedgerNamespace)
}

// errNULInID refuses a business id or a transfer key that contains the scope
// separator (see seatPrefix).
var errNULInID = errors.New("billing: id text must not contain a NUL byte")

func (a *TigerBeetleAdapter) accountID(
	seat Seat, p tigerbeetle.Prefix, currency, businessID string,
) (tigerbeetle.ID, error) {
	if strings.Contains(businessID, tigerbeetle.ScopeSeparator) {
		return tigerbeetle.ID{}, fmt.Errorf("billing: derive account id: %w", errNULInID)
	}
	id, err := tigerbeetle.AccountID(p, currency, a.seatPrefix(seat)+businessID)
	if err != nil {
		return id, fmt.Errorf("billing: derive account id: %w", err)
	}
	return id, nil
}

// transferID derives the id of a transfer the adapter creates for seat from
// its key: TransferID(seatPrefix + key). Every transfer id the adapter derives
// goes through it, so a key with a NUL byte is refused everywhere.
func (a *TigerBeetleAdapter) transferID(seat Seat, key string) (tigerbeetle.ID, error) {
	if strings.Contains(key, tigerbeetle.ScopeSeparator) {
		return tigerbeetle.ID{}, errNULInID
	}
	return tigerbeetle.TransferID(a.seatPrefix(seat) + key)
}
