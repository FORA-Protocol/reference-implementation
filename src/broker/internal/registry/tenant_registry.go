package registry

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"time"

	"gopkg.in/yaml.v3"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/configuredfile"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/logging"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/repo"
)

// TenantRegistryFile is the hosted-tenant registry file the Broker re-reads at
// run time, in the same YAML shape as the bootstrap file. Each entry's id is the
// tenant id. The Refresher calls Sync at the start of every pass.
//
// The rule is tolerant, where the bootstrap file's is strict. A file that does
// not parse is logged and leaves the registry as it was. An entry that lacks a
// required field, holds a field of the wrong type, or whose upsert fails, is
// logged and skipped, and the other entries still apply. Nothing is ever removed.
// An entry whose id names an exchange at another domain is skipped too: the file
// never moves an exchange to another domain, as the bootstrap file may.
//
// The file is read again when its modification time changes, on the next pass
// after a read failed, and on the next pass after an upsert failed, so a seat
// skipped by a passing error is retried. An invalid entry stays skipped until the file changes. The writer
// replaces the file by rename, so a read sees a whole file.
//
// Not safe for concurrent Sync calls; the Refresher runs its passes one at a time.
type TenantRegistryFile struct {
	path    string
	repo    repo.ExchangeRepo
	logger  *slog.Logger
	modTime time.Time
}

// NewTenantRegistryFile builds the reader over the file at path. No I/O happens
// here, so a file that does not exist yet is not an error: the writer may
// create it after the Broker starts.
func NewTenantRegistryFile(path string, r repo.ExchangeRepo, logger *slog.Logger) *TenantRegistryFile {
	return &TenantRegistryFile{path: path, repo: r, logger: logger}
}

// Sync applies the file when its modification time changed since the last read.
func (f *TenantRegistryFile) Sync(ctx context.Context) {
	info, err := os.Stat(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		f.logger.DebugContext(ctx, "broker.registry.tenant_file.absent", "path", f.path)
		return
	}
	if err != nil {
		f.logger.WarnContext(ctx, "broker.registry.tenant_file.stat", "path", f.path, "err", err)
		return
	}
	if info.ModTime().Equal(f.modTime) {
		return
	}
	data, err := configuredfile.Read(f.path)
	if err != nil {
		// Not cached: a read that failed, say on permissions, is tried again on the
		// next pass, because repairing permissions does not change the mtime.
		f.logger.WarnContext(ctx, "broker.registry.tenant_file.unreadable", "path", f.path, "err", err)
		return
	}
	f.modTime = info.ModTime()
	var file tenantFile
	if err := yaml.Unmarshal(data, &file); err != nil {
		f.logger.WarnContext(ctx, "broker.registry.tenant_file.unreadable", "path", f.path, "err", err)
		return
	}
	applied := 0
	for i := range file.Exchanges {
		if f.apply(ctx, &file.Exchanges[i]) {
			applied++
		}
	}
	f.logger.InfoContext(ctx, "broker.registry.tenant_file.applied",
		"path", f.path, "entries", len(file.Exchanges), "applied", applied)
}

// tenantFile keeps each entry as a node, so a field of the wrong type in one
// entry fails that entry alone, not the whole file.
type tenantFile struct {
	Exchanges []yaml.Node `yaml:"exchanges"`
}

// apply decodes, validates and upserts one entry, logging why when it is skipped.
func (f *TenantRegistryFile) apply(ctx context.Context, node *yaml.Node) bool {
	var entry BootstrapEntry
	e := &entry
	err := node.Decode(e)
	if err == nil {
		err = validate(e)
	}
	if err != nil {
		f.logger.WarnContext(ctx, "broker.registry.tenant_file.entry_invalid",
			"exchange_id", e.ID, "domain", e.Domain, "err", err)
		return false
	}
	if _, err := f.repo.UpsertFromTenantFile(ctx, repo.Exchange{
		ID: e.ID, Domain: e.Domain, Endpoint: e.Endpoint, TrustLevel: e.TrustLevel,
		SupportedProfiles: e.SupportedProfiles, Priority: e.Priority,
	}); err != nil {
		attrs := []any{"exchange_id", e.ID, "domain", e.Domain, "err", err}
		// The usual cause: another row already owns this domain. Name it, so an
		// operator sees both ids without querying the registry.
		if owner, gerr := f.repo.GetByDomain(ctx, e.Domain); gerr == nil && owner.ID != e.ID {
			attrs = append(attrs, "domain_owner_id", owner.ID)
		}
		f.logger.Log(ctx, logging.LevelFor(ctx, err, slog.LevelWarn), "broker.registry.tenant_file.entry_failed", attrs...)
		// Read the file again on the next pass: the failure may not last.
		f.modTime = time.Time{}
		return false
	}
	return true
}
