package indexers

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/secrets"
)

func faultKind(err error) newznab.ErrorKind {
	var f *newznab.Fault
	if errors.As(err, &f) {
		return f.Kind
	}
	return ""
}

func TestEmptyFaultNeverReportsIndexerProblemsAsNoRelease(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	fail := func(reasons ...string) []Skipped {
		var out []Skipped
		for i, r := range reasons {
			out = append(out, Skipped{Indexer: string(rune('a' + i)), Reason: r})
		}
		return out
	}
	for _, tc := range []struct {
		name string
		m    MultiResult
		want newznab.ErrorKind
	}{
		{"answered_empty", MultiResult{Answered: 1}, ""},
		{"answered_with_other_outage", MultiResult{Answered: 1, Failed: fail("provider_outage")}, ""},
		{"auth_surfaces_even_when_answered", MultiResult{Answered: 1, Failed: fail("provider_outage", "authentication")}, newznab.ErrAuth},
		{"rate_surfaces_even_when_answered", MultiResult{Answered: 2, Failed: fail("rate_limit")}, newznab.ErrRate},
		{"auth_before_rate", MultiResult{Failed: fail("rate_limit", "authentication")}, newznab.ErrAuth},
		{"all_outage", MultiResult{Failed: fail("provider_outage", "provider_outage")}, newznab.ErrOutage},
		{"all_malformed_is_outage_not_contract", MultiResult{Failed: fail("malformed_response")}, newznab.ErrOutage},
		{"unsupported_everywhere_is_outage", MultiResult{Failed: fail("unsupported_capability", "malformed_response")}, newznab.ErrOutage},
		{"transport_error_text", MultiResult{Failed: fail("dial tcp: connection refused")}, newznab.ErrOutage},
		{"all_cooling", MultiResult{CoolingUntil: now.Add(90 * time.Second)}, newznab.ErrOutage},
		{"cooldown_already_over", MultiResult{CoolingUntil: now.Add(-time.Second)}, ""},
		{"nothing_enabled", MultiResult{Skipped: []Skipped{{"a", "disabled"}}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.m.EmptyFault(now)
			if faultKind(err) != tc.want || (tc.want == "" && err != nil) {
				t.Fatalf("got %v want %q", err, tc.want)
			}
			// A cooldown end is never copied into the job's retry time: an
			// operator may clear the cooldown early.
			var f *newznab.Fault
			if errors.As(err, &f) && f.Kind == newznab.ErrOutage && f.RetryAfter != 0 {
				t.Fatalf("outage carries a retry delay: %+v", f)
			}
		})
	}
}

// Against real fixture fleets: answered, failed and cooling indexers are
// counted so an empty search is explained correctly.
func TestMultiSearchExplainsEmptyResults(t *testing.T) {
	ctx := context.Background()
	fleet := func(t *testing.T, specs map[string]string) Fixtures {
		t.Helper()
		dir := t.TempDir()
		store, err := acquire.Open(ctx, filepath.Join(dir, "app.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { store.Close() })
		vault, err := secrets.Open(filepath.Join(dir, "secrets.json"), "")
		if err != nil {
			t.Fatal(err)
		}
		fx := Fixtures{Registry: store, Credentials: vault}
		for name, mode := range specs {
			ix := &modeIndexer{key: name + "-fixture-credential", mode: mode}
			srv := ix.serve()
			t.Cleanup(srv.Close)
			if err := store.AddIndexer(ctx, acquire.IndexerConfig{Key: name, Label: name, Endpoint: srv.URL,
				CredentialSlot: "indexer-" + name, DailyLimit: 50, Priority: 1}); err != nil {
				t.Fatal(err)
			}
			if err := vault.Put("indexer-"+name, ix.key); err != nil {
				t.Fatal(err)
			}
			if d := fx.DiagnoseIndexer(ctx, name, vault); d.Outcome != "ok" {
				t.Fatalf("probe %s: %+v", name, d)
			}
			if err := store.SetIndexerEnabled(ctx, name, true); err != nil {
				t.Fatal(err)
			}
		}
		return fx
	}
	req := newznab.SearchRequest{Title: "Film 2020"}
	t.Run("interactive_only", func(t *testing.T) {
		fx := fleet(t, map[string]string{"manual": ""})
		store := fx.Registry.(*acquire.Store)
		if err := store.SetIndexerUsage(ctx, "manual", acquire.IndexerUsage{Interactive: true}); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		auto, err := fx.Search(ctx, Movies, req, now)
		if err != nil || auto.Answered != 0 || len(auto.Failed) != 0 || len(auto.Skipped) != 1 {
			t.Fatalf("automatic search: %+v %v", auto, err)
		}
		feed, err := fx.Recent(ctx, Movies, 10, 1, now)
		if err != nil || len(feed.Pages) != 0 || len(feed.Failed) != 0 || len(feed.Skipped) != 1 {
			t.Fatalf("feed: %+v %v", feed, err)
		}
		manual, err := fx.SearchFor(ctx, Movies, req, now, Interactive)
		if err != nil || manual.Answered != 1 || len(manual.Skipped) != 0 {
			t.Fatalf("interactive: %+v %v", manual, err)
		}
	})

	t.Run("every_indexer_down", func(t *testing.T) {
		fx := fleet(t, map[string]string{"down": "outage", "broken": "malformed"})
		res, err := fx.Search(ctx, Movies, req, time.Now())
		if err != nil || res.Answered != 0 || len(res.Failed) != 2 || faultKind(res.EmptyFault(time.Now())) != newznab.ErrOutage {
			t.Fatalf("%+v %v", res, err)
		}
	})
	t.Run("one_answered_empty", func(t *testing.T) {
		fx := fleet(t, map[string]string{"down": "outage", "empty": ""})
		res, err := fx.Search(ctx, Movies, req, time.Now())
		if err != nil || res.Answered != 1 || res.EmptyFault(time.Now()) != nil {
			t.Fatalf("%+v %v", res, err)
		}
	})
	t.Run("rate_limited_then_cooling", func(t *testing.T) {
		fx := fleet(t, map[string]string{"limited": "rate-retry"})
		res, err := fx.Search(ctx, Movies, req, time.Now())
		var first *newznab.Fault
		if err != nil || !errors.As(res.EmptyFault(time.Now()), &first) || first.Kind != newznab.ErrRate || first.RetryAfter != 2*time.Minute {
			t.Fatalf("first search: %+v %v", res, err)
		}
		now := time.Now()
		res, err = fx.Search(ctx, Movies, req, now)
		if err != nil || res.Answered != 0 || len(res.Failed) != 0 || res.CoolingUntil.IsZero() {
			t.Fatalf("second search should skip the cooling indexer: %+v %v", res, err)
		}
		var f *newznab.Fault
		if err := res.EmptyFault(now); !errors.As(err, &f) || f.Kind != newznab.ErrOutage || f.RetryAfter != 0 {
			t.Fatalf("cooling explanation: %v", err)
		}
	})
}
