package virtualimport

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/silo"
)

type countingCaps struct {
	silo.Fixture
	calls int
	fail  error
}

func (c *countingCaps) Capabilities(context.Context) (silo.Capabilities, error) {
	c.calls++
	if c.fail != nil {
		return silo.Capabilities{}, c.fail
	}
	return c.Caps, nil
}

// Live defect: a 39-episode season pack stopped at episode 4. Every notify
// and observation re-read three Silo capability documents, the media
// server answered 429, and the coordinator reported a provider outage.
// Capabilities are now reused within a TTL, and a 429 is a rate limit that
// keeps its Retry-After.
func TestCoordinatorCachesCapabilitiesAndClassifiesRateLimits(t *testing.T) {
	ctx := context.Background()
	server := &countingCaps{Fixture: silo.Fixture{Caps: silo.Capabilities{Autoscan: true, Catalog: true}}}
	c, err := NewCoordinator(&Manager{}, server)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := c.capabilities(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if server.calls != 3 {
		t.Fatalf("zero TTL must read every time, got %d reads", server.calls)
	}
	c, _ = NewCoordinator(&Manager{}, server)
	c.CapabilityTTL = time.Minute
	server.calls = 0
	for range 5 {
		if caps, err := c.capabilities(ctx); err != nil || !caps.Catalog {
			t.Fatalf("cached capabilities: %+v %v", caps, err)
		}
	}
	if server.calls != 1 {
		t.Fatalf("capabilities read %d times within the TTL", server.calls)
	}

	limited := &countingCaps{fail: &silo.Fault{Status: 429, RetryAfter: 2 * time.Second}}
	c, _ = NewCoordinator(&Manager{}, limited)
	_, err = c.capabilities(ctx)
	var f *acquire.Fault
	if !errors.As(err, &f) || f.Class != acquire.RateLimit || f.RetryAfter != 2*time.Second {
		t.Fatalf("429 not classified as a rate limit: %v", err)
	}
	down := &countingCaps{fail: &silo.Fault{Status: 503}}
	c, _ = NewCoordinator(&Manager{}, down)
	if _, err = c.capabilities(ctx); !errors.As(err, &f) || f.Class != acquire.Outage {
		t.Fatalf("503 not an outage: %v", err)
	}
}
