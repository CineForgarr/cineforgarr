package rsssync

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/indexers"
	"github.com/cineforgarr/cineforgarr/next/internal/newznab"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
)

func res(id string, attrs ...string) newznab.Result {
	m := map[string]string{}
	for i := 0; i+1 < len(attrs); i += 2 {
		m[attrs[i]] = attrs[i+1]
	}
	return newznab.Result{ID: id, Title: "Unrelated.Title.Never.Parsed", Attributes: m}
}

func TestMatchMoviesUsesOnlyExactIdentities(t *testing.T) {
	w := []Movie{{TMDB: 900001, IMDb: "tt9000010"}, {TMDB: 900004}, {TMDB: 900005, IMDb: "tt0000555"}}
	pages := []indexers.FeedPage{{Indexer: "ix", Results: []newznab.Result{
		res("a", "tmdbid", "900001"),                    // hit by TMDB
		res("b", "imdb", "9000010"),                     // hit by IMDb digits
		res("c", "imdbid", "tt0000555"),                 // hit via imdbid spelling, leading zeros
		res("d", "tmdbid", "900004", "imdb", "1234567"), // TMDB hit, IMDb unknown for this title: fine
		res("e"),                     // no identity: ignored
		res("f", "tmdbid", "424242"), // not wanted
		res("g", "tmdbid", "900001", "imdb", "555"),     // two wanted titles
		res("h", "tmdbid", "424242", "imdb", "9000010"), // IMDb wanted, TMDB names another
		res("i", "tmdbid", "900001", "imdb", "7777777"), // IMDb disagrees with a known one
		res("j", "tmdbid", "-1", "imdb", "abc"),         // garbage
	}}}
	hits, amb := MatchMovies(w, pages)
	want := []Hit{
		{scheduler.KindMovieSearch, "movie:900001", "ix:a"},
		{scheduler.KindMovieSearch, "movie:900001", "ix:b"},
		{scheduler.KindMovieSearch, "movie:900005", "ix:c"},
		{scheduler.KindMovieSearch, "movie:900004", "ix:d"},
	}
	if !reflect.DeepEqual(hits, want) || amb != 3 {
		t.Fatalf("hits %+v ambiguous %d", hits, amb)
	}
}

func TestMatchSeasonsNeedsTVDBAndSeason(t *testing.T) {
	w := []Season{{Series: 900002, TVDB: 81189, Season: 1}, {Series: 900003, TVDB: 5000, Season: 2},
		{Series: 900008, TVDB: 6000, Season: 1}, {Series: 900009, TVDB: 6000, Season: 1}}
	pages := []indexers.FeedPage{{Indexer: "ix", Results: []newznab.Result{
		res("a", "tvdbid", "81189", "season", "1", "episode", "3"),
		res("b", "tvdbid", "5000", "season", "S02"),
		res("c", "tvdbid", "81189"),                // no season
		res("d", "tvdbid", "81189", "season", "2"), // season not wanted
		res("e", "season", "1"),                    // no series identity
		res("f", "tvdbid", "6000", "season", "1"),  // two series share a TVDB id
	}}}
	hits, amb := MatchSeasons(w, pages)
	want := []Hit{
		{scheduler.KindEpisodeSearch, "tv:900002:s01", "ix:a"},
		{scheduler.KindEpisodeSearch, "tv:900003:s02", "ix:b"},
	}
	if !reflect.DeepEqual(hits, want) || amb != 1 {
		t.Fatalf("hits %+v ambiguous %d", hits, amb)
	}
}

type fakeFeeds struct {
	pages map[indexers.MediaKind][]indexers.FeedPage
	calls []indexers.MediaKind
	err   error
}

func (f *fakeFeeds) Recent(_ context.Context, k indexers.MediaKind, limit, _ int, _ time.Time) (indexers.RecentResult, error) {
	f.calls = append(f.calls, k)
	if f.err != nil {
		return indexers.RecentResult{}, f.err
	}
	return indexers.RecentResult{Pages: f.pages[k], Failed: []indexers.Skipped{{Indexer: "down", Reason: "outage"}}}, nil
}

// End to end against the real scheduler store: a feed item for a wanted,
// backed-off title brings its search forward once; a repeat of the same item
// on the next pass does not; nothing is created for unwanted titles.
func TestRunExpeditesExistingSearchesOnly(t *testing.T) {
	ctx := context.Background()
	s, err := scheduler.Open(ctx, filepath.Join(t.TempDir(), "s.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	t0 := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	for _, task := range []scheduler.Task{
		{Kind: scheduler.KindMovieSearch, Subject: "movie:900001", Origin: "backlog", Priority: 50},
		{Kind: scheduler.KindEpisodeSearch, Subject: "tv:900002:s01", Origin: "backlog", Priority: 50},
	} {
		if _, _, err := s.Enqueue(ctx, task, t0); err != nil {
			t.Fatal(err)
		}
	}
	// Both ran and backed off.
	ls, err := s.Lease(ctx, scheduler.Conditions{}, t0)
	if err != nil || len(ls) != 2 {
		t.Fatalf("lease: %d %v", len(ls), err)
	}
	for _, l := range ls {
		if err := s.Complete(ctx, l, scheduler.Outcome{Result: scheduler.Retry, Detail: "no eligible release"}, t0); err != nil {
			t.Fatal(err)
		}
	}
	feeds := &fakeFeeds{pages: map[indexers.MediaKind][]indexers.FeedPage{
		indexers.Movies:     {{Indexer: "ok", Results: []newznab.Result{res("r1", "tmdbid", "900001"), res("r2", "tmdbid", "424242")}}},
		indexers.Television: {{Indexer: "ok", Results: []newznab.Result{res("r3", "tvdbid", "81189", "season", "1")}}},
	}}
	w := Wanted{Movies: []Movie{{TMDB: 900001}}, Seasons: []Season{{Series: 900002, TVDB: 81189, Season: 1}}}
	now := t0.Add(time.Minute)
	rep, err := Run(ctx, feeds, w, s, 96, now)
	if err != nil || rep.Items != 3 || rep.Matched != 2 || rep.Expedited != 2 || len(rep.Failed) != 2 {
		t.Fatalf("first pass: %+v %v", rep, err)
	}
	if ls, _ := s.Lease(ctx, scheduler.Conditions{}, now); len(ls) != 2 {
		t.Fatalf("expedited searches not due: %d", len(ls))
	} else {
		for _, l := range ls {
			_ = s.Complete(ctx, l, scheduler.Outcome{Result: scheduler.Retry, Detail: "release rejected"}, now)
		}
	}
	later := now.Add(time.Minute)
	if rep, err := Run(ctx, feeds, w, s, 96, later); err != nil || rep.Matched != 2 || rep.Expedited != 0 {
		t.Fatalf("repeat items defeated backoff: %+v %v", rep, err)
	}
	if ts, _ := s.Tasks(ctx, []scheduler.State{scheduler.Queued, scheduler.Leased}, 10); len(ts) != 2 {
		t.Fatalf("work created: %d tasks", len(ts))
	}

	// Nothing wanted: no feed is read at all.
	feeds.calls = nil
	if _, err := Run(ctx, feeds, Wanted{}, s, 96, later); err != nil || len(feeds.calls) != 0 {
		t.Fatalf("read feeds with nothing wanted: %v %v", feeds.calls, err)
	}
	// A feed pass error is returned, not swallowed.
	feeds.err = errors.New("registry unavailable")
	if _, err := Run(ctx, feeds, w, s, 96, later); err == nil {
		t.Fatal("feed error swallowed")
	}
}
