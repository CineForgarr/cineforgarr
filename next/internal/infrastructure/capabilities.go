package infrastructure

import (
	"context"

	"github.com/cineforgarr/cineforgarr/next/internal/silo"
)

type Integration struct {
	Name     string   `json:"name"`
	Status   string   `json:"status"`
	Features []string `json:"features"`
}

// ReferenceIntegrations describes the available adapters, not the health or
// support level of any installed service. No probing is performed.
func ReferenceIntegrations() []Integration {
	return []Integration{
		{Name: "InfiniDysk", Status: "fixture_only", Features: []string{"SAB queue/history correlation", "virtual asset manifest boundary"}},
		{Name: "Silo", Status: "fixture_only", Features: []string{"capability negotiation", "catalog evidence boundary"}},
		{Name: "Native Newznab", Status: "fixture_only", Features: []string{"capability probe", "movie and TV search", "request budgets"}},
		{Name: "Local discovery lists", Status: "supported", Features: []string{"list import", "rule preview", "admission budgets"}},
		{Name: "SABnzbd", Status: "planned", Features: []string{}},
		{Name: "NZBGet", Status: "planned", Features: []string{}},
		{Name: "AltMount", Status: "planned", Features: []string{}},
		{Name: "Riven", Status: "planned", Features: []string{}},
		{Name: "Plex", Status: "planned", Features: []string{}},
		{Name: "Jellyfin", Status: "planned", Features: []string{}},
		{Name: "Emby", Status: "planned", Features: []string{}},
		{Name: "Prowlarr compatibility", Status: "planned", Features: []string{}},
		{Name: "qBittorrent and other torrent clients", Status: "planned", Features: []string{}},
		{Name: "Live metadata providers", Status: "planned", Features: []string{}},
		{Name: "Physical storage", Status: "planned", Features: []string{}},
		{Name: "Hybrid storage", Status: "planned", Features: []string{"per-library planning only"}},
	}
}

type SiloCapabilities interface {
	Capabilities(context.Context) (silo.Capabilities, error)
}

// DescribeSiloFixture reads only the injected fixture capability interface.
// Playback progress is not the same as active-playback telemetry.
func DescribeSiloFixture(ctx context.Context, client SiloCapabilities) Integration {
	out := Integration{Name: "Silo", Status: "not_configured", Features: []string{}}
	if client == nil {
		return out
	}
	caps, err := client.Capabilities(ctx)
	if err != nil {
		out.Status = "fixture_unavailable"
		return out
	}
	out.Status = "fixture_only"
	for _, feature := range []struct {
		has  bool
		name string
	}{{caps.Autoscan, "autoscan"}, {caps.Catalog, "catalog lookup"}, {caps.Accessible, "accessibility evidence"}, {caps.PlaybackProgress, "playback progress evidence"}} {
		if feature.has {
			out.Features = append(out.Features, feature.name)
		}
	}
	return out
}
