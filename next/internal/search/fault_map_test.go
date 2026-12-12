package search

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
)

// Every indexer fault maps to one acquisition class; only a rate limit or
// a known unavailability window carries a retry delay.
func TestIndexerFaultClassification(t *testing.T) {
	for _, tc := range []struct {
		in    error
		class acquire.Class
		after time.Duration
	}{
		{&newznab.Fault{Kind: newznab.ErrAuth}, acquire.Auth, 0},
		{&newznab.Fault{Kind: newznab.ErrRate, RetryAfter: time.Minute}, acquire.RateLimit, time.Minute},
		{&newznab.Fault{Kind: newznab.ErrOutage}, acquire.Outage, 0},
		{&newznab.Fault{Kind: newznab.ErrOutage, RetryAfter: 10 * time.Minute}, acquire.Outage, 10 * time.Minute},
		{&newznab.Fault{Kind: newznab.ErrReleaseGone}, acquire.Release, 0},
		{&newznab.Fault{Kind: newznab.ErrMalformed}, acquire.Contract, 0},
		{&newznab.Fault{Kind: newznab.ErrUnsupported}, acquire.Contract, 0},
		{&newznab.Fault{Kind: newznab.ErrUnsafeURL}, acquire.Contract, 0},
		{&newznab.Fault{Kind: "future_kind"}, acquire.Outage, 0},
		{fmt.Errorf("wrapped: %w", &newznab.Fault{Kind: newznab.ErrAuth}), acquire.Auth, 0},
		{errors.New("dial tcp: connection refused"), acquire.Outage, 0},
	} {
		var f *acquire.Fault
		if err := mapIndexerFault(tc.in); !errors.As(err, &f) || f.Class != tc.class || f.RetryAfter != tc.after {
			t.Errorf("%v: got %+v want %s/%s", tc.in, f, tc.class, tc.after)
		}
	}
}
