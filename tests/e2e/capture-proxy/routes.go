package main

import (
	"fmt"
	"strings"
)

// routes decides where a request goes, from the host its caller named.
//
// zones maps a DNS zone to the service that answers for every name in it. The
// stack's wildcard-DNS sidecar points a whole zone (the identity service's
// agents, the suite's per-test agents and sites) at the TLS front, so the
// network's DNS cannot name the service behind such a name: it would answer with
// the front, or not at all. A name in no zone is forwarded to itself, resolved
// through the network's DNS.
type routes struct {
	zones map[string]string
}

// parseRoutes reads the zone table, "zone=service,...", which may be empty.
func parseRoutes(zoneList string) (routes, error) {
	zones := map[string]string{}
	for _, raw := range strings.Split(zoneList, ",") {
		item := strings.TrimSpace(raw)
		if item == "" {
			continue
		}
		zone, service, ok := strings.Cut(item, "=")
		zone, service = strings.ToLower(strings.TrimSpace(zone)), strings.TrimSpace(service)
		if !ok || zone == "" || service == "" {
			return routes{}, fmt.Errorf("%s: %q is not zone=service", zonesEnv, item)
		}
		zones[zone] = service
	}
	return routes{zones: zones}, nil
}

// upstreamHost is the name the request is forwarded to: the service its zone
// names, or the host itself.
func (r routes) upstreamHost(host string) string {
	host = strings.ToLower(host)
	for zone, service := range r.zones {
		if host == zone || strings.HasSuffix(host, "."+zone) {
			return service
		}
	}
	return host
}
