package seatsetup

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// rotateInput is what rotate is asked to do. With no flag beside --tenant it
// does the next due step of the rotation; each other flag forces one step.
type rotateInput struct {
	tenantID    string
	publishOnly bool
	switchKey   bool
	retire      bool
	revoke      string
}

func parseRotate(args []string, r *runner) (rotateInput, error) {
	var in rotateInput
	fs := newFlags("rotate", r.deps.Stderr)
	fs.StringVar(&in.tenantID, "tenant", "", "the seat's tenant id")
	fs.BoolVar(&in.publishOnly, "publish-only", false, "only publish the next key")
	fs.BoolVar(&in.switchKey, "switch", false, "only switch signing to the next key")
	fs.BoolVar(&in.retire, "retire", false, "only retire the previous key")
	fs.StringVar(&in.revoke, "revoke", "", "delete this key at once (a suspended seat only)")
	if err := parseFlags(fs, args); err != nil {
		return in, err
	}
	r.rec.res.TenantID = in.tenantID
	if err := checkTenantID(in.tenantID); err != nil {
		return in, err
	}
	n := 0
	for _, set := range []bool{in.publishOnly, in.switchKey, in.retire, in.revoke != ""} {
		if set {
			n++
		}
	}
	if n > 1 {
		return in, inputError("rotate: --publish-only, --switch, --retire and --revoke exclude each other")
	}
	if in.revoke != "" && (in.revoke != filepath.Base(in.revoke) || in.revoke == "." || in.revoke == "..") {
		return in, inputError("--revoke %q cannot name a key file", in.revoke)
	}
	return in, nil
}

// keyState is the seat's keys as the history and the key folder show them.
type keyState struct {
	// signing is the signing key's history; nil when it has none.
	signing *repo.TenantKey
	// next is the published key that has never signed; nil when there is none.
	next *repo.TenantKey
	// unrecorded is a key file with no history that is not the signing key:
	// a next key whose publication a run did not record.
	unrecorded string
	// previous are the keys that signed once and are not retired.
	previous []repo.TenantKey
	// known are the refs of every key in the history or the folder.
	known map[string]bool
}

// revoked reports whether the signing key was revoked.
func (s keyState) revoked() bool { return s.signing != nil && s.signing.RetiredAt != nil }

// readKeyState reads the seat's key history and its key folder.
func (r *runner) readKeyState(ctx context.Context, seat repo.Tenant) (keyState, error) {
	keys, err := r.tenantKeys().List(ctx, seat.ID)
	if err != nil {
		return keyState{}, failure("read the seat's keys: %w", err)
	}
	entries, err := os.ReadDir(r.keyDir(seat.ID))
	if err != nil {
		return keyState{}, failure("read the key folder: %w", err)
	}
	st := keyState{known: map[string]bool{}}
	for i := range keys {
		k := &keys[i]
		st.known[k.KeyRef] = true
		switch {
		case k.KeyRef == seat.Ed25519KeyRef:
			st.signing = k
		case k.RetiredAt != nil:
		case k.SwitchedAt != nil:
			st.previous = append(st.previous, *k)
		case st.next != nil:
			return keyState{}, failure("the seat has two next keys, %s and %s", st.next.KeyRef, k.KeyRef)
		default:
			st.next = k
		}
	}
	for _, e := range entries {
		ref := e.Name()
		if ref == seat.Ed25519KeyRef || st.known[ref] {
			continue
		}
		if st.unrecorded != "" || st.next != nil {
			return keyState{}, failure("the key folder holds %s with no history beside another next key", ref)
		}
		st.unrecorded = ref
		st.known[ref] = true
	}
	st.known[seat.Ed25519KeyRef] = true
	return st, nil
}

// rotate performs one step of the seat's key rotation: the next due one, or
// the one a flag forces.
func rotate(ctx context.Context, r *runner, args []string) error {
	in, err := parseRotate(args, r)
	if err != nil {
		return err
	}
	unlock, err := r.lockSeat(ctx, in.tenantID)
	if err != nil {
		return err
	}
	defer unlock()
	seat, err := r.readSeat(ctx, in.tenantID)
	if err != nil {
		return err
	}
	if seat.Status == repo.TenantStatusPending {
		return inputError("the seat %q is pending: only an active or a suspended seat rotates its key", seat.ID)
	}
	st, err := r.readKeyState(ctx, seat)
	if err != nil {
		return err
	}
	step := func(name string, fn func() (outcome, error)) error { return r.rec.step(ctx, name, fn) }
	switch {
	case in.revoke != "":
		return step("revoke", func() (outcome, error) { return r.revokeKey(ctx, seat, st, in.revoke) })
	case in.publishOnly:
		return step("publish", func() (outcome, error) { return r.publishKey(ctx, seat, &st) })
	case in.switchKey:
		return step("switch", func() (outcome, error) { return r.switchKey(ctx, &seat, st) })
	case in.retire:
		return step("retire", func() (outcome, error) { return r.retireKeys(ctx, seat, st) })
	}
	return r.rotateDue(ctx, &seat, st, step)
}

// rotateDue performs the next due step. A revoked signing key is replaced at
// once: the next key is published if there is none, and signing switches to
// it in the same run.
func (r *runner) rotateDue(
	ctx context.Context, seat *repo.Tenant, st keyState, step func(string, func() (outcome, error)) error,
) error {
	now := r.deps.Clock.Now()
	publish := func() (outcome, error) { return r.publishKey(ctx, *seat, &st) }
	switchTo := func() (outcome, error) { return r.switchKey(ctx, seat, st) }
	switch {
	case st.revoked():
		if st.next == nil {
			if err := step("publish", publish); err != nil {
				return err
			}
		}
		return step("switch", switchTo)
	case st.unrecorded != "", st.next == nil && len(st.previous) == 0:
		return step("publish", publish)
	case st.next != nil:
		if from := st.next.PublishedAt.Add(keyLeadTime); now.Before(from) {
			return step("pending", func() (outcome, error) {
				return skipped("the next key %s switches from %s", st.next.KeyRef, stamp(from)), nil
			})
		}
		return step("switch", switchTo)
	}
	from, err := st.retireFrom()
	if err != nil {
		return step("retire", func() (outcome, error) { return outcome{}, err })
	}
	if now.Before(from) {
		return step("pending", func() (outcome, error) {
			return skipped("the previous key %s is retired from %s", st.previous[0].KeyRef, stamp(from)), nil
		})
	}
	return step("retire", func() (outcome, error) { return r.retireKeys(ctx, *seat, st) })
}

// publishKey is the publish step: it records a key file found with no history,
// or creates the next key file and then records it. A crash between the two
// leaves a file the next run records, so the lead time restarts from then.
func (r *runner) publishKey(ctx context.Context, seat repo.Tenant, st *keyState) (outcome, error) {
	if st.next != nil {
		return outcome{}, inputError("the next key %s is published already", st.next.KeyRef)
	}
	now := r.deps.Clock.Now()
	ref, detail := st.unrecorded, "recorded the key file %s found with no history: it can sign from %s"
	if ref == "" {
		ref, detail = "ed25519-"+now.UTC().Format(keyRefLayout), "published the next key %s: it can sign from %s"
		if st.known[ref] {
			return outcome{}, failure("a key named %s exists already: run rotate again in a second", ref)
		}
		if err := createKeyFile(r.keyDir(seat.ID), ref); err != nil {
			return outcome{}, failure("create the key file %s: %w", ref, err)
		}
	} else if _, err := readSeatKey(r.keyDir(seat.ID), ref); err != nil {
		return outcome{}, failure("the key file with no history cannot be used: %w", err)
	}
	if err := r.inTx(ctx, func(tx pgx.Tx) error {
		_, err := r.tenantKeys().RecordPublished(ctx, tx, seat.ID, ref, now)
		return err
	}); err != nil {
		return outcome{}, failure("record the key %s published: %w", ref, err)
	}
	st.next, st.unrecorded = &repo.TenantKey{KeyRef: ref, PublishedAt: now}, ""
	return done(detail, ref, stamp(now.Add(keyLeadTime))), nil
}

// switchKey is the switch step: the next key signs from now, once it has been
// published for the lead time. A seat whose signing key was revoked switches
// at once: it is suspended and signs nothing, and resume waits the lead time.
func (r *runner) switchKey(ctx context.Context, seat *repo.Tenant, st keyState) (outcome, error) {
	if st.next == nil {
		return outcome{}, inputError("the seat has no published next key to switch to: run rotate first")
	}
	now := r.deps.Clock.Now()
	from := st.next.PublishedAt.Add(keyLeadTime)
	if !st.revoked() && now.Before(from) {
		return outcome{}, inputError("the next key %s switches from %s", st.next.KeyRef, stamp(from))
	}
	if _, err := readSeatKey(r.keyDir(seat.ID), st.next.KeyRef); err != nil {
		return outcome{}, failure("the next key cannot be used: %w", err)
	}
	if err := r.inTx(ctx, func(tx pgx.Tx) error {
		return r.tenantKeys().RecordSwitch(ctx, tx, seat.ID, st.next.KeyRef, now)
	}); err != nil {
		return outcome{}, failure("switch to the key %s: %w", st.next.KeyRef, err)
	}
	previous := seat.Ed25519KeyRef
	seat.Ed25519KeyRef = st.next.KeyRef
	return done("the seat signs with %s instead of %s", seat.Ed25519KeyRef, previous), nil
}

// retireFrom is when the previous keys may be retired: keyRetention after the
// signing key began to sign.
func (s keyState) retireFrom() (time.Time, error) {
	if len(s.previous) == 0 {
		return time.Time{}, inputError("the seat has no previous key to retire")
	}
	if s.signing == nil || s.signing.SwitchedAt == nil {
		return time.Time{}, failure("the signing key has no recorded switch, so the retention cannot be timed")
	}
	return s.signing.SwitchedAt.Add(keyRetention), nil
}

// retireKeys is the retire step: each previous key's file is deleted, then the
// key is marked retired. A crash between the two leaves a missing file the
// next run marks.
func (r *runner) retireKeys(ctx context.Context, seat repo.Tenant, st keyState) (outcome, error) {
	from, err := st.retireFrom()
	if err != nil {
		return outcome{}, err
	}
	if now := r.deps.Clock.Now(); now.Before(from) {
		return outcome{}, inputError("the previous key %s is retired from %s", st.previous[0].KeyRef, stamp(from))
	}
	refs := make([]string, 0, len(st.previous))
	for _, k := range st.previous {
		if err := r.deleteKey(ctx, seat.ID, k.KeyRef); err != nil {
			return outcome{}, err
		}
		refs = append(refs, k.KeyRef)
	}
	return done("retired %v", refs), nil
}

// revokeKey deletes a key of a suspended seat at once and marks it retired.
// When it was the signing key, the next rotate replaces it.
func (r *runner) revokeKey(ctx context.Context, seat repo.Tenant, st keyState, ref string) (outcome, error) {
	if seat.Status != repo.TenantStatusSuspended {
		return outcome{}, inputError("the seat %q is %s: suspend it before revoking a key", seat.ID, seat.Status)
	}
	if !st.known[ref] {
		return outcome{}, inputError("the seat has no key %s", ref)
	}
	if err := r.deleteKey(ctx, seat.ID, ref); err != nil {
		return outcome{}, err
	}
	if ref == seat.Ed25519KeyRef {
		return done("revoked the signing key %s: run rotate to sign with a new key", ref), nil
	}
	return done("revoked the key %s", ref), nil
}

// deleteKey deletes the key's file, a file already missing included, and then
// marks the key retired.
func (r *runner) deleteKey(ctx context.Context, tenantID, ref string) error {
	if err := os.Remove(filepath.Join(r.keyDir(tenantID), ref)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return failure("delete the key file %s: %w", ref, err)
	}
	now := r.deps.Clock.Now()
	if err := r.inTx(ctx, func(tx pgx.Tx) error {
		_, err := r.tenantKeys().RecordRetired(ctx, tx, tenantID, ref, now)
		return err
	}); err != nil {
		return failure("record the key %s retired: %w", ref, err)
	}
	return nil
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }
