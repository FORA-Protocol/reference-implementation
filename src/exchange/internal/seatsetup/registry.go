package seatsetup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/brokerentry"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/configuredfile"
)

// registryLockWait bounds the wait for the registry lock and for the seat's
// run lock, and registryLockPoll is how often a waiting run tries again.
const (
	registryLockWait = 30 * time.Second
	registryLockPoll = 100 * time.Millisecond
)

// registryFile is the file's root. Each entry stays a node, so an entry this
// run does not change is written back with every field it had.
type registryFile struct {
	Exchanges []yaml.Node `yaml:"exchanges"`
}

// entryChange is one change to the seat's entry, which is matched by domain.
type entryChange struct {
	domain string
	trust  string
	// newID is the id of an entry this change adds. Empty refuses to add one.
	newID string
	// onlyIfAbsent keeps an entry that exists, whatever its trust level.
	onlyIfAbsent bool
}

func (r *runner) registryPath() string { return r.seatPath("broker", "seats.yml") }

// setBrokerEntry applies ch to the registry file under the registry lock. An
// entry for the domain keeps its id and changes only its trust level; without
// one, an entry is added under ch.newID. No entry is ever removed.
func (r *runner) setBrokerEntry(ctx context.Context, ch entryChange) (outcome, error) {
	path := r.registryPath()
	if err := os.MkdirAll(filepath.Dir(path), publicDirMode); err != nil {
		return outcome{}, failure("create the registry folder: %w", err)
	}
	unlock, err := r.lockFile(ctx, path+".lock", "registry lock")
	if err != nil {
		return outcome{}, err
	}
	defer unlock()
	entries, err := readRegistry(path)
	if err != nil {
		return outcome{}, failure("read the registry file: %w", err)
	}
	out, changed, err := applyEntryChange(&entries, ch)
	if err != nil || !changed {
		return out, err
	}
	raw, err := yaml.Marshal(registryFile{Exchanges: entries})
	if err != nil {
		return outcome{}, failure("encode the registry file: %w", err)
	}
	if _, err := replaceFile(path, raw, publicFileMode); err != nil {
		return outcome{}, failure("write the registry file: %w", err)
	}
	return out, nil
}

// applyEntryChange changes or adds the seat's entry in entries, kept in id
// order, and reports whether the file changed.
func applyEntryChange(entries *[]yaml.Node, ch entryChange) (outcome, bool, error) {
	idOwner := ""
	for i := range *entries {
		n := &(*entries)[i]
		var e brokerentry.Entry
		if err := n.Decode(&e); err != nil {
			return outcome{}, false, failure("an entry of the registry file does not parse: %w", err)
		}
		if !sameHost(e.Domain, ch.domain) {
			if e.ID == ch.newID {
				idOwner = e.Domain
			}
			continue
		}
		if ch.onlyIfAbsent || e.TrustLevel == ch.trust {
			return kept("the entry %s is %s", e.ID, e.TrustLevel), false, nil
		}
		setMappingValue(n, "trust_level", ch.trust)
		return done("set the entry %s %s", e.ID, ch.trust), true, nil
	}
	if ch.newID == "" {
		return outcome{}, false, inputError("the registry file has no entry for %s: "+
			"run prepare with --broker-exchange-id first", ch.domain)
	}
	// The Broker matches entries by id: a second domain under one id would
	// replace the first seat's routing and trust.
	if idOwner != "" {
		return outcome{}, false, inputError("the Broker id %s already names %s in the registry file: "+
			"pass another --broker-exchange-id", ch.newID, idOwner)
	}
	var n yaml.Node
	if err := n.Encode(brokerentry.ForSeat(ch.newID, ch.domain, ch.trust)); err != nil {
		return outcome{}, false, failure("encode the entry: %w", err)
	}
	*entries = append(*entries, n)
	slices.SortStableFunc(*entries, func(a, b yaml.Node) int { return strings.Compare(nodeID(&a), nodeID(&b)) })
	return done("added the entry %s %s", ch.newID, ch.trust), true, nil
}

// readRegistry reads the entries of the registry file; a missing file has
// none.
func readRegistry(path string) ([]yaml.Node, error) {
	raw, err := configuredfile.Read(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f registryFile
	if err := yaml.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	return f.Exchanges, nil
}

// setMappingValue sets key's value in the mapping node n, adding the key when
// it is missing.
func setMappingValue(n *yaml.Node, key, value string) {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			n.Content[i+1].SetString(value)
			return
		}
	}
	k, v := &yaml.Node{}, &yaml.Node{}
	k.SetString(key)
	v.SetString(value)
	n.Content = append(n.Content, k, v)
}

func nodeID(n *yaml.Node) string {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == "id" {
			return n.Content[i+1].Value
		}
	}
	return ""
}

// lockFile takes an exclusive flock on path, waiting at most registryLockWait
// for a run that holds it. The returned function releases it. what names the
// lock in errors.
func (r *runner) lockFile(ctx context.Context, path, what string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, publicFileMode) //nolint:gosec // the seat directory's lock
	if err != nil {
		return nil, failure("open the %s: %w", what, err)
	}
	fd := int(f.Fd()) //nolint:gosec // a file descriptor fits in an int
	deadline := r.deps.Clock.Now().Add(registryLockWait)
	for {
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(fd, syscall.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = f.Close()
			return nil, failure("take the %s: %w", what, err)
		}
		if !r.deps.Clock.Now().Before(deadline) {
			_ = f.Close()
			return nil, &Error{Kind: KindDeadline, Err: fmt.Errorf(
				"another run held the %s %s for %s", what, path, registryLockWait)}
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-r.deps.Clock.After(registryLockPoll):
		}
	}
}
