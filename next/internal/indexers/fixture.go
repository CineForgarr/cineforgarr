// Package indexers wires stored configuration to the Newznab adapter in the
// offline harness. There is deliberately no live registry transport here.
package indexers

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/egress"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
)

type Registry interface {
	Indexer(context.Context, string) (acquire.IndexerConfig, error)
	Indexers(context.Context) ([]acquire.IndexerConfig, error)
	IndexerCooldown(context.Context, string, time.Time) (time.Time, error)
	RecordIndexerCapabilities(context.Context, string, acquire.IndexerCapabilities, time.Time) error
	newznab.RequestLedger
}

type CredentialResolver interface {
	ResolveIndexerKey(context.Context, string) (string, error)
}

type Fixtures struct {
	Registry    Registry
	Credentials CredentialResolver
	// Egress, when set by the operator from the owner's configuration file,
	// admits allowlisted real indexer endpoints through the hardened egress
	// transport. Without it only literal-loopback fixtures are reachable.
	Egress *egress.Policy
}

func literalLoopback(host string) bool {
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Zone() == "" && ip.Unmap().IsLoopback()
}

// capProbe is permission to issue only a bounded caps request against a
// configured fixture even when searches are disabled. A successful probe
// proves reachability and capability XML, not access to authenticated search.
func (f Fixtures) client(ctx context.Context, key string, capProbe bool) (*newznab.Client, func(), error) {
	if f.Registry == nil || f.Credentials == nil {
		return nil, nil, errors.New("fixture registry and credential resolver are required")
	}
	cfg, err := f.Registry.Indexer(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	if !capProbe && !cfg.Enabled {
		return nil, nil, errors.New("fixture indexer is disabled")
	}
	// Refuse the destination before resolving any credential for it.
	if f.Egress != nil {
		if err := f.Egress.Check(cfg.Endpoint); err != nil {
			return nil, nil, fmt.Errorf("indexer endpoint refused: %w", err)
		}
	} else if u, err := url.Parse(cfg.Endpoint); err != nil || !literalLoopback(u.Hostname()) {
		return nil, nil, errors.New("offline indexer requires an explicit loopback address")
	}
	auth, err := f.Credentials.ResolveIndexerKey(ctx, cfg.CredentialSlot)
	if err != nil {
		return nil, nil, errors.New("indexer credential unavailable")
	}
	options := newznab.Options{
		KnownCapabilities: f.recentCapabilities(ctx, cfg.Key, capProbe),
		IndexerKey:        cfg.Key, DailyLimit: cfg.DailyLimit, Ledger: f.Registry,
		MinInterval:  time.Duration(cfg.MinIntervalMS) * time.Millisecond,
		AuthCooldown: time.Duration(cfg.AuthCooldownS) * time.Second,
		RateCooldown: time.Duration(cfg.RateLimitCooldownS) * time.Second,
	}
	if f.Egress != nil {
		options.Client, options.Timeout = f.Egress.Client(15*time.Second), 15*time.Second
		options.AllowPlainHTTP = f.Egress.AllowsPlainHTTP(cfg.Endpoint)
		result, err := newznab.New(cfg.Endpoint, auth, options)
		if err != nil {
			return nil, nil, err
		}
		return result, func() {}, nil
	}
	dialer := net.Dialer{Timeout: 2 * time.Second}
	transport := &http.Transport{
		// Do not use environment proxies or DNS in the fixture transport.
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, _, err := net.SplitHostPort(address)
			if err != nil || !literalLoopback(host) {
				return nil, errors.New("offline indexer rejected non-loopback dial")
			}
			return dialer.DialContext(ctx, network, address)
		},
		DisableKeepAlives: true,
	}
	options.Client, options.Timeout = &http.Client{Transport: transport}, 3*time.Second
	result, err := newznab.New(cfg.Endpoint, auth, options)
	if err != nil {
		return nil, nil, err
	}
	return result, transport.CloseIdleConnections, nil
}

// capabilityStore is implemented by the acquisition store.
type capabilityStore interface {
	IndexerCapabilitiesFor(context.Context, string) (acquire.IndexerCapabilities, error)
}

// CapabilityReuse is how long an operator capability probe is trusted for
// searches before t=caps is requested again with each search.
const CapabilityReuse = 24 * time.Hour

func (f Fixtures) recentCapabilities(ctx context.Context, key string, probing bool) *newznab.Capabilities {
	store, ok := f.Registry.(capabilityStore)
	if probing || !ok {
		return nil
	}
	c, err := store.IndexerCapabilitiesFor(ctx, key)
	if err != nil || c.ProbedAt <= 0 || time.Since(time.UnixMilli(c.ProbedAt)) > CapabilityReuse {
		return nil
	}
	return &newznab.Capabilities{MovieSearch: c.MovieSearch, SupportedParams: c.MovieParams, TVSearch: c.TVSearch,
		TVParams: c.TVParams, Categories: c.Categories, MaxResults: c.MaxResults}
}

// FetchNZB downloads one release through the enabled indexer that listed it.
// It is charged to that indexer's request ledger like a search.
func (f Fixtures) FetchNZB(ctx context.Context, key, id string, maxBytes int64) ([]byte, error) {
	c, closeClient, err := f.client(ctx, key, false)
	if err != nil {
		return nil, err
	}
	defer closeClient()
	return c.FetchNZB(ctx, id, maxBytes)
}

func (f Fixtures) TestConnection(ctx context.Context, key string) (newznab.Capabilities, error) {
	c, closeClient, err := f.client(ctx, key, true)
	if err != nil {
		return newznab.Capabilities{}, err
	}
	defer closeClient()
	caps, err := c.Capabilities(ctx)
	if err != nil {
		return caps, err
	}
	err = f.Registry.RecordIndexerCapabilities(ctx, key, acquire.IndexerCapabilities{
		MovieSearch: caps.MovieSearch, MovieParams: caps.SupportedParams,
		TVSearch: caps.TVSearch, TVParams: caps.TVParams,
		Categories: caps.Categories, MaxResults: caps.MaxResults,
	}, time.Now())
	return caps, err
}

func (f Fixtures) SearchMoviePage(ctx context.Context, key string, req newznab.SearchRequest) (newznab.Page, error) {
	c, closeClient, err := f.client(ctx, key, false)
	if err != nil {
		return newznab.Page{}, err
	}
	defer closeClient()
	return c.SearchMoviePage(ctx, req)
}

func (f Fixtures) SearchTVPage(ctx context.Context, key string, req newznab.SearchRequest) (newznab.Page, error) {
	c, closeClient, err := f.client(ctx, key, false)
	if err != nil {
		return newznab.Page{}, err
	}
	defer closeClient()
	return c.SearchTVPage(ctx, req)
}
