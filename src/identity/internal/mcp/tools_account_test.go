//go:build integration

package mcp_test

import (
	"strings"
	"testing"
	"time"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/FORA-Protocol/protocol/sdk/go/helpers"
)

// TestStatus_AsksTheNamedExchangeAndMarksTheAnswerAuthoritative drives the
// per-Exchange mode. Its request carries no identifying field beyond the
// recipient, so the signature is the only thing telling the Exchange whose
// status to answer with.
func TestStatus_AsksTheNamedExchangeAndMarksTheAnswerAuthoritative(t *testing.T) {
	f := newFixture(t)
	f.exchange.statusResp = &forav1.GetAccountStatusResponse{
		Ver: helpers.ProtocolVersion, BillingRef: "acct-123", Active: false,
	}
	a := f.provision(t, "dev-one")

	out := callTool[statusResult](t, f.connect(t, a.Token), "fora_status", map[string]any{
		"exchange": f.exchange.Domain(t),
	})

	if len(out.Accounts) != 1 {
		t.Fatalf("status returned %d entries for one named Exchange, want 1", len(out.Accounts))
	}
	entry := out.Accounts[0]
	if entry.Source != "exchange" {
		t.Errorf("source = %q, want the authoritative marker", entry.Source)
	}
	if !entry.Registered {
		t.Error("registered = false for an account the Exchange reported")
	}
	if entry.BillingRef != "acct-123" {
		t.Errorf("billing_ref = %q, want acct-123", entry.BillingRef)
	}
	if entry.Active == nil || *entry.Active {
		t.Errorf("active = %v, want the inactive account the Exchange reported", entry.Active)
	}
	assertComparableStamp(t, "the authoritative entry", entry.AsOf)
	if call := onlyCall(t, f.exchange); call.KeyID != a.Thumbprint {
		t.Errorf("signed with %q, want the caller's key %q", call.KeyID, a.Thumbprint)
	}
}

// TestStatus_ReadsAConformantNoAccountAnswerAsNoAccount is the same answer from
// a peer that follows the contract rather than this deployment.
//
// The protocol's no-account answer is an ORDINARY response carrying an empty
// account handle — the field's own contract says so. The sibling test above
// drives the NotFound this deployment's Exchange sends instead, and both have to
// reach the agent as the same thing: an agent working out where it still needs
// to register cannot be told a different story depending on whose Exchange it
// asked.
//
// This case was read as an account until the branch that answers it was written.
// Every non-error response was taken as confirmation, so a conformant peer's
// "you have no account" became registered=true with a blank handle, and a local
// hint was written claiming an account that does not exist.
func TestStatus_ReadsAConformantNoAccountAnswerAsNoAccount(t *testing.T) {
	f := newFixture(t)
	// The peer's default answer already IS this shape — a response carrying only
	// the protocol version — and it is staged explicitly so the test says what it
	// drives rather than depending on a default that could change under it.
	f.exchange.statusResp = &forav1.GetAccountStatusResponse{Ver: helpers.ProtocolVersion}
	a := f.provision(t, "dev-one")
	session := f.connect(t, a.Token)

	out := callTool[statusResult](t, session, "fora_status", map[string]any{
		"exchange": f.exchange.Domain(t),
	})

	if len(out.Accounts) != 1 {
		t.Fatalf("status returned %d entries, want 1", len(out.Accounts))
	}
	entry := out.Accounts[0]
	if entry.Registered {
		t.Error("registered = true where the Exchange answered with an empty handle")
	}
	// Null rather than false, for the same reason as the NotFound case: nobody
	// said the account is suspended, they said there is no account, and false
	// renders as suspended.
	if entry.Active != nil {
		t.Errorf("active = %v, want null where there is no account to be active", *entry.Active)
	}
	if entry.BillingRef != "" {
		t.Errorf("billing_ref = %q, want none", entry.BillingRef)
	}

	// And no hint was left behind. A note recorded here would have the
	// no-argument mode keep naming an account the Exchange has just denied.
	hints := callTool[statusResult](t, session, "fora_status", nil)
	if len(hints.Accounts) != 0 {
		t.Errorf("an answer of \"no account\" left %d hints: %+v", len(hints.Accounts), hints.Accounts)
	}
}

// TestStatus_ForgetsAHintTheExchangeContradicts pins the correction path. A note
// the authority has just said is wrong is known-false rather than merely stale,
// and leaving it would have the no-argument mode keep listing an account that
// does not exist.
func TestStatus_ForgetsAHintTheExchangeContradicts(t *testing.T) {
	f := newFixture(t)
	a := f.provision(t, "dev-one")
	session := f.connect(t, a.Token)
	callTool[registerResult](t, session, "fora_register", registerArgs(t, f))
	if got := callTool[statusResult](t, session, "fora_status", nil); len(got.Accounts) != 1 {
		t.Fatalf("the registration left %d hints, want 1", len(got.Accounts))
	}

	// The operator closes the account at the Exchange. Nothing tells the adapter.
	f.exchange.failWith(connect.NewError(connect.CodeNotFound, errStub("no account")))
	callTool[statusResult](t, session, "fora_status", map[string]any{
		"exchange": f.exchange.Domain(t),
	})

	if got := callTool[statusResult](t, session, "fora_status", nil); len(got.Accounts) != 0 {
		t.Errorf("the hint survived a contradiction from the Exchange: %+v", got.Accounts)
	}
}

// TestStatus_RecordsAHintForARegistrationMadeElsewhere is the other direction of
// the correction path, and the only way a hint can appear for an account this
// adapter did not open.
//
// An agent can register at an Exchange through some other client, or an operator
// can create the account by hand. The note-backed list would never mention it,
// so a confirmed status answer writes the note. Without this, the pair is
// half-tested: the suite proves a contradicted hint is dropped and proves
// nothing about a confirmed one appearing.
func TestStatus_RecordsAHintForARegistrationMadeElsewhere(t *testing.T) {
	f := newFixture(t)
	// The account this test is about. It has to be STAGED: an Exchange answering
	// with an empty handle is saying the agent holds no account, so the default
	// response is the opposite of the scenario named above.
	f.exchange.statusResp = &forav1.GetAccountStatusResponse{
		Ver: helpers.ProtocolVersion, BillingRef: "acct-elsewhere", Active: true,
	}
	a := f.provision(t, "dev-one")
	session := f.connect(t, a.Token)

	// This agent has never called fora_register, so there is no note to refresh.
	if got := callTool[statusResult](t, session, "fora_status", nil); len(got.Accounts) != 0 {
		t.Fatalf("a fresh agent already has %d hints: %+v", len(got.Accounts), got.Accounts)
	}

	// The Exchange confirms an account it knows about and this adapter does not.
	named := callTool[statusResult](t, session, "fora_status", map[string]any{
		"exchange": f.exchange.Domain(t),
	})
	if len(named.Accounts) != 1 || !named.Accounts[0].Registered {
		t.Fatalf("the Exchange's answer did not report an account: %+v", named.Accounts)
	}

	hints := callTool[statusResult](t, session, "fora_status", nil)
	if len(hints.Accounts) != 1 {
		t.Fatalf("the confirmed account left %d hints, want 1: %+v", len(hints.Accounts), hints.Accounts)
	}
	if got := hints.Accounts[0].Exchange; got != f.exchange.Domain(t) {
		t.Errorf("the hint names %q, want the Exchange that confirmed the account", got)
	}
	if got := hints.Accounts[0].Source; got != "local_hint" {
		t.Errorf("the recorded entry is marked %q, want the hint marker", got)
	}
}

// TestStatus_AnAgentWithNoRegistrationsGetsAnEmptyList pins that having
// registered nowhere is an answer. It is the state every agent starts in, so an
// error there would make the tool unusable exactly when it is most useful.
func TestStatus_AnAgentWithNoRegistrationsGetsAnEmptyList(t *testing.T) {
	f := newFixture(t)
	a := f.provision(t, "dev-one")

	out := callTool[statusResult](t, f.connect(t, a.Token), "fora_status", nil)
	if len(out.Accounts) != 0 {
		t.Fatalf("a fresh agent has %d hints, want none", len(out.Accounts))
	}
}

// TestStatus_FORARefusalSurfaces keeps the case the old suite pinned: a genuine
// refusal is still a failure. status is the tool an agent calls to find out WHY
// something else was refused, so reporting an empty account when the Exchange is
// unreachable would be actively misleading.
func TestStatus_FORARefusalSurfaces(t *testing.T) {
	f := newFixture(t)
	f.exchange.failWith(connect.NewError(connect.CodeUnavailable, errStub("exchange is down")))
	a := f.provision(t, "dev-one")

	msg := callToolErr(t, f.connect(t, a.Token), "fora_status", map[string]any{
		"exchange": f.exchange.Domain(t),
	})
	if !strings.Contains(msg, "fora_status") {
		t.Errorf("tool error %q, want it to name the tool that failed", msg)
	}
	if !strings.Contains(msg, "exchange is down") {
		t.Errorf("tool error %q, want it to carry the Exchange's message", msg)
	}
}

// The note store's own failures. Three production paths decide what an agent is
// told when this service's local record cannot be read or written, and each one
// answers differently on purpose. Driving them needs a real store outage, which
// closing the service's pool produces: on the two account legs nothing else is
// behind that pool — the bearer is a signed token and the signing key comes from
// Vault — so what fails is exactly the note reads and writes.

// TestStatus_WithoutAnExchangeFailsWhenTheNoteStoreCannotAnswer is the one path
// where a note failure IS the answer.
//
// This mode has nothing but the local record to report, so an empty list would
// be a wrong answer rather than a degraded one. The agent gets a sentence naming
// what it can do instead, and the operator gets the cause on the same
// call_failed event every other failure of this surface produces — same level,
// same op field — so one query covers the whole surface.
func TestStatus_WithoutAnExchangeFailsWhenTheNoteStoreCannotAnswer(t *testing.T) {
	f := newFixture(t)
	a := f.provision(t, "dev-one")
	session := f.connect(t, a.Token)
	callTool[registerResult](t, session, "fora_register", registerArgs(t, f))

	f.pool.Close()

	msg := callToolErr(t, session, "fora_status", nil)
	if msg == "" {
		t.Fatal("the hint list answered with the note store down; an empty list would be a wrong answer")
	}
	if !strings.Contains(msg, "ask about one Exchange by name") {
		t.Errorf("error %q does not tell the agent what it can do instead", msg)
	}
	lines := f.logs.Find("identity.mcp.call_failed")
	if len(lines) != 1 {
		t.Fatalf("the note-store failure produced %d call_failed lines, want 1: %v", len(lines), lines)
	}
	if !strings.Contains(lines[0], `"op":"fora_status"`) {
		t.Errorf("line %s does not carry the op an operator filters on", lines[0])
	}
}

// TestRegister_SucceedsWhenTheNoteCannotBeRecorded is the opposite disposition,
// and the one that would be most damaging to get wrong.
//
// The Exchange has already accepted the registration by the time the note is
// written. Failing the call here would tell the agent its registration did not
// happen when it did, and the only thing actually lost is a hint the next status
// call rebuilds. So the failure is logged and the call succeeds — and the log
// line is named for the STORE rather than for either tool, because this same
// write happens on the status path too.
func TestRegister_SucceedsWhenTheNoteCannotBeRecorded(t *testing.T) {
	f := newFixture(t)
	// Staged for the status leg at the end, which asks about the account this
	// test has just opened. The default answer carries an empty handle, which is
	// the Exchange saying there is no account.
	f.exchange.statusResp = &forav1.GetAccountStatusResponse{
		Ver: helpers.ProtocolVersion, BillingRef: "acct-123", Active: true,
	}
	a := f.provision(t, "dev-one")
	session := f.connect(t, a.Token)

	f.pool.Close()

	out := callTool[registerResult](t, session, "fora_register", registerArgs(t, f))
	if out.Exchange != f.exchange.Domain(t) {
		t.Fatalf("a registration the Exchange accepted was reported as failed: %+v", out)
	}
	if lines := f.logs.Find("identity.mcp.notes.record_failed"); len(lines) != 1 {
		t.Fatalf("the unrecorded note produced %d lines, want 1: %v", len(lines), lines)
	}
	if lines := f.logs.Find("identity.mcp.call_failed"); len(lines) != 0 {
		t.Errorf("the call was reported as failed: %v", lines)
	}
	// The authoritative mode still answers: it asks the Exchange and never reads
	// the note store to produce its entry.
	got := callTool[statusResult](t, session, "fora_status",
		map[string]any{"exchange": f.exchange.Domain(t)})
	if len(got.Accounts) != 1 || !got.Accounts[0].Registered {
		t.Errorf("the per-Exchange answer degraded with the note store down: %+v", got.Accounts)
	}
}

// TestStatus_SucceedsWhenAContradictedNoteCannotBeForgotten is the third path,
// and it has the same disposition as recording for the same reason: the answer
// the caller asked for is already in hand.
//
// The Exchange says there is no account, which makes the local note known-false.
// Dropping it is bookkeeping beside an answer, so a store that will not take the
// delete is logged and the caller still gets the Exchange's answer.
func TestStatus_SucceedsWhenAContradictedNoteCannotBeForgotten(t *testing.T) {
	f := newFixture(t)
	a := f.provision(t, "dev-one")
	session := f.connect(t, a.Token)
	callTool[registerResult](t, session, "fora_register", registerArgs(t, f))
	f.exchange.failWith(connect.NewError(connect.CodeNotFound,
		errStub("not registered for paid content yet")))

	f.pool.Close()

	out := callTool[statusResult](t, session, "fora_status",
		map[string]any{"exchange": f.exchange.Domain(t)})
	if len(out.Accounts) != 1 || out.Accounts[0].Registered {
		t.Fatalf("the Exchange's answer was lost with the note store down: %+v", out.Accounts)
	}
	if lines := f.logs.Find("identity.mcp.notes.forget_failed"); len(lines) != 1 {
		t.Fatalf("the undeleted note produced %d lines, want 1: %v", len(lines), lines)
	}
	if lines := f.logs.Find("identity.mcp.call_failed"); len(lines) != 0 {
		t.Errorf("the call was reported as failed: %v", lines)
	}
}

// assertComparableStamp holds an as_of to the contract the field's own comment
// states: RFC 3339 in UTC, so two entries from different sources are directly
// comparable.
//
// Asserting only that the string is non-empty leaves that contract untested. The
// renderer could format a different layout, or stop converting to UTC so entries
// carry the local offset, and every assertion would still pass while the entries
// stopped being comparable — which is the exact failure the format exists to
// prevent. Both modes are checked, because they are two renderings an agent puts
// side by side.
func assertComparableStamp(t *testing.T, where, asOf string) {
	t.Helper()
	if asOf == "" {
		t.Errorf("%s has no as_of; an entry is only useful with its age", where)
		return
	}
	at, err := time.Parse(time.RFC3339, asOf)
	if err != nil {
		t.Errorf("%s carries as_of %q, which is not RFC 3339: %v", where, asOf, err)
		return
	}
	if _, offset := at.Zone(); offset != 0 {
		t.Errorf("%s carries as_of %q, which is offset %ds from UTC; entries from two "+
			"sources are only directly comparable in one zone", where, asOf, offset)
	}
}
