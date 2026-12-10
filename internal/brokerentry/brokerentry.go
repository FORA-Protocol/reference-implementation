// Package brokerentry is the format of the Broker's exchange registry files:
// the operator's bootstrap file and the seat registry file. The Broker reads
// them and the seat setup program writes the seat registry file, both through
// this one type, so a change to the format changes both sides at build time.
package brokerentry

import "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"

// The trust levels an entry may carry, spelled as the Broker's trust_level
// enum spells them.
const (
	TrustDiscovered = "DISCOVERED"
	TrustVerified   = "VERIFIED"
	TrustPreferred  = "PREFERRED"
	TrustBlocked    = "BLOCKED"
)

// Entry is one exchanges[] item of a registry file.
type Entry struct {
	ID                string   `yaml:"id"`
	Domain            string   `yaml:"domain"`
	Endpoint          string   `yaml:"endpoint"`
	TrustLevel        string   `yaml:"trust_level"`
	Priority          int32    `yaml:"priority"`
	SupportedProfiles []string `yaml:"supported_profiles,flow"`
}

// File is a registry file's root.
type File struct {
	Exchanges []Entry `yaml:"exchanges"`
}

// ForSeat is the entry a seat of this deployment gets: its own domain as the
// endpoint, the default priority and every profile the deployment sells: the
// Exchange's own list, so a profile added there reaches the Broker entry too.
func ForSeat(id, domain, trust string) Entry {
	return Entry{
		ID: id, Domain: domain, Endpoint: "https://" + domain, TrustLevel: trust, Priority: 10,
		SupportedProfiles: forawellknown.ExchangeProfiles(),
	}
}
