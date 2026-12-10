// Package registry reconciles exchange bootstrap entries with the database
// and refreshes exchange health in the background.
package registry

import (
	"context"
	"errors"
	"fmt"
	"io"

	"gopkg.in/yaml.v3"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/brokerentry"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/repo"
)

// BootstrapEntry models one exchange definition from the operator's registry
// file, the path to which arrives in BROKER_REGISTRY_FILE. It is the format the
// seat setup program writes, so the two cannot disagree.
type BootstrapEntry = brokerentry.Entry

// LoadFromReader decodes bootstrap entries from an arbitrary reader.
func LoadFromReader(r io.Reader) ([]BootstrapEntry, error) {
	var file brokerentry.File
	if err := yaml.NewDecoder(r).Decode(&file); err != nil {
		return nil, fmt.Errorf("registry: decode bootstrap: %w", err)
	}
	for i := range file.Exchanges {
		if err := validate(&file.Exchanges[i]); err != nil {
			return nil, err
		}
	}
	return file.Exchanges, nil
}

// Reconcile upserts every bootstrap entry into the exchange repo.
func Reconcile(ctx context.Context, exchangeRepo repo.ExchangeRepo, entries []BootstrapEntry) error {
	for _, e := range entries {
		_, err := exchangeRepo.UpsertFromBootstrap(ctx, repo.Exchange{
			ID:                e.ID,
			Domain:            e.Domain,
			Endpoint:          e.Endpoint,
			TrustLevel:        e.TrustLevel,
			SupportedProfiles: e.SupportedProfiles,
			Priority:          e.Priority,
		})
		if err != nil {
			return fmt.Errorf("registry: upsert %s: %w", e.ID, err)
		}
	}
	return nil
}

func validate(e *BootstrapEntry) error {
	if e.ID == "" {
		return errors.New("registry: exchange id is required")
	}
	if e.Domain == "" {
		return fmt.Errorf("registry: domain is required for %s", e.ID)
	}
	if e.Endpoint == "" {
		return fmt.Errorf("registry: endpoint is required for %s", e.ID)
	}
	if e.TrustLevel == "" {
		e.TrustLevel = "DISCOVERED"
	}
	return nil
}
