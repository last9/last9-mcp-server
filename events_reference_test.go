package main

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"last9-mcp/internal/events"
	"last9-mcp/internal/prompts"
)

type eventRoute struct{ discover, investigate string }

func eventRoutes(reference string) map[string]eventRoute {
	routes := map[string]eventRoute{}
	for _, line := range strings.Split(reference, "\n") {
		cells := strings.Split(line, "|")
		if len(cells) != 5 {
			continue
		}
		name := strings.Trim(strings.TrimSpace(cells[1]), "`")
		if strings.HasPrefix(name, "last9.") {
			routes[name] = eventRoute{discover: cells[2], investigate: cells[3]}
		}
	}
	return routes
}

// Every events/list descriptor points agents at last9://reference/events, so a
// served event without a routing row, or with other tools, sends them astray.
func TestEventsReferenceRoutesEveryServedEvent(t *testing.T) {
	_, served := initializeOver(t, "")
	routes := eventRoutes(prompts.EventsReference)
	catalog := events.CatalogFor(nil, false)
	for _, d := range catalog {
		route, ok := routes[d.Name]
		if !ok {
			t.Errorf("last9://reference/events has no routing row for %s", d.Name)
			continue
		}
		discover := slices.Sorted(maps.Keys(namedTools(route.discover, served)))
		if !slices.Equal(discover, slices.Sorted(slices.Values(d.DiscoveryTools))) {
			t.Errorf("%s routing row discovers with %v, want _meta.discoveryTools %v", d.Name, discover, d.DiscoveryTools)
		}
		investigate := slices.Sorted(maps.Keys(namedTools(route.investigate, served)))
		if !slices.Equal(investigate, slices.Sorted(slices.Values(d.InvestigateWith))) {
			t.Errorf("%s routing row investigates with %v, want _meta.investigateWith %v", d.Name, investigate, d.InvestigateWith)
		}
	}
	for name := range routes {
		if !slices.ContainsFunc(catalog, func(d events.EventDescriptor) bool { return d.Name == name }) {
			t.Errorf("last9://reference/events routes %s, which events/list does not serve", name)
		}
	}
}
