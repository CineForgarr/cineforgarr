package search

import (
	"context"
	"strings"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

type sinkFunc func(context.Context, newznab.Result) (string, error)

func (f sinkFunc) Store(ctx context.Context, r newznab.Result) (string, error) {
	return f(ctx, r)
}

func TestSelectorFallsThroughRankedRowsWithoutReusingFailedReference(t *testing.T) {
	i := &fixtureIndexer{rows: []newznab.Result{
		{ID: "first-wrong", Title: "Fixture.2020.2160p.WEB-DL"},
		{ID: "wrong-sequel", Title: "Fixture.Part.II.2024.2160p.WEB-DL"},
		{ID: "wrong-show", Title: "Fixture.2024.S01E02.2160p.WEB-DL"},
		{ID: "a", Title: "Fixture.2024.2160p.WEB-DL", DownloadURL: "https://fixture.invalid/file?token=rotated"},
		{ID: "b", Title: "Alternate.Title.2024.1080p.WEB-DL"},
	}}
	s := &Selector{Indexer: i, Preferences: release.Preferences{QualityFallback: []string{"2160p", "1080p"}},
		Identity: func(context.Context, string) (MovieIdentity, error) {
			return MovieIdentity{Title: "Fixture", Year: 2024, Aliases: []string{"Alternate Title"}}, nil
		},
		References: sinkFunc(func(_ context.Context, r newznab.Result) (string, error) {
			if r.ID != "a" && r.ID != "b" {
				t.Errorf("wrong media reached protected reference sink: %q", r.ID)
			}
			return "fixture:" + r.ID, nil
		})}
	first, err := s.Select(context.Background(), "tmdb:42")
	if err != nil || first != "fixture:a" {
		t.Fatalf("first selection %q %v", first, err)
	}
	next, err := s.SelectAlternative(context.Background(), "tmdb:42", []string{first})
	if err != nil || next != "fixture:b" {
		t.Fatalf("fallback selection %q %v", next, err)
	}
	s.References = sinkFunc(func(_ context.Context, r newznab.Result) (string, error) {
		return strings.Split(r.DownloadURL, "?")[0], nil
	})
	if ref, err := s.Select(context.Background(), "tmdb:42"); ref != "" {
		t.Fatalf("accepted raw reference: %q", ref)
	} else if f, ok := err.(*acquire.Fault); !ok || f.Class != acquire.Contract {
		t.Fatalf("wrong error: %v", err)
	}
}
