package acquire

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestCancelOnlyUnclaimedLocalIntentAcrossRestart(t *testing.T) {
	r := setup(t, 1)
	first := r.add("tmdb:18")
	r.step(2) // selected but no submission permission yet
	if err := r.s.Cancel(bg, first.ID); err != nil {
		t.Fatal(err)
	}
	r.reopen()
	r.check(first.ID, Canceled, "")
	r.idle()
	second := r.add("tmdb:19")
	r.step(2)
	selected := r.check(second.ID, Selected, "")
	if _, granted, err := r.db.claim(bg, selected, r.now, 1); err != nil || !granted {
		t.Fatalf("reservation: %t %v", granted, err)
	}
	if err := r.s.Cancel(bg, second.ID); !errors.Is(err, ErrCancelUnsafe) {
		t.Fatalf("claimed intent cancellation: %v", err)
	}
	r.check(second.ID, Submitting, "")
	if r.b.submits != 0 {
		t.Fatal("cancel triggered a backend mutation")
	}
}

type alternativesFixture struct {
	selected string
	excluded []string
}

func (*alternativesFixture) Select(context.Context, string) (string, error) {
	return "fixture:first", nil
}
func (f *alternativesFixture) SelectAlternative(_ context.Context, _ string, excluded []string) (string, error) {
	f.excluded = slices.Clone(excluded)
	return f.selected, nil
}

func TestDefinitiveReleaseFailureAllowsBoundedAlternativeAcrossRestart(t *testing.T) {
	r := setup(t, 1)
	f := &alternativesFixture{selected: "fixture:second"}
	configure := func() {
		t.Helper()
		p := r.p
		p.MaxAttempts = 2
		p.Now = func() time.Time { return r.now }
		var err error
		r.s, err = NewServiceWithSearcher(r.db, r.b, r.l, f, p)
		if err != nil {
			t.Fatal(err)
		}
	}
	configure()
	j := r.add("tmdb:17")
	r.step(5)
	first := r.check(j.ID, Acquiring, "")
	r.b.statusFault = &Fault{Class: Release, Definitive: true}
	r.step(1)
	reselection := r.check(j.ID, Searching, Release)
	if reselection.Key != "" || reselection.Receipt != "" || reselection.Release != "" {
		t.Fatalf("failed attempt still active: %+v", reselection)
	}
	r.idle() // delay before a new selection
	r.reopen()
	configure()
	r.now = r.now.Add(time.Second)
	r.step(1)
	second := r.check(j.ID, Selected, "")
	if second.Release != "fixture:second" || !slices.Equal(f.excluded, []string{"fixture:first"}) {
		t.Fatalf("alternative %q excluded %v", second.Release, f.excluded)
	}
	r.step(1)
	r.check(j.ID, Selected, Budget) // failed attempt still counts
	if r.b.submits != 1 {
		t.Fatalf("unexpected same-day submission count %d", r.b.submits)
	}
	r.now = r.now.Add(time.Minute)
	r.step(3) // second submit, begin polling, second definitive failure
	r.check(j.ID, Failed, Release)
	r.idle()
	_, _, history, err := r.db.DetailWithAttempts(bg, j.ID)
	if err != nil || len(history) != 2 || history[0].Receipt != first.Receipt || !history[0].Failed ||
		history[1].Key == first.Key || history[1].Receipt == first.Receipt || !history[1].Failed {
		t.Fatalf("attempt history=%+v error=%v", history, err)
	}
}

func TestUncertainWriteNeverSelectsAlternative(t *testing.T) {
	r := setup(t, 3)
	f := &alternativesFixture{selected: "fixture:second"}
	p := r.p
	p.MaxAttempts = 2
	p.Now = func() time.Time { return r.now }
	s, err := NewServiceWithSearcher(r.db, r.b, r.l, f, p)
	if err != nil {
		t.Fatal(err)
	}
	r.s = s
	r.b.submitFault = &Fault{Class: Unknown}
	r.b.findFault = &Fault{Class: Contract}
	j := r.add("tmdb:18")
	r.step(5)
	r.check(j.ID, Intervention, Contract)
	r.idle()
	if r.b.submits != 1 || len(f.excluded) != 0 {
		t.Fatal("an ambiguous submission reached alternative selection")
	}
}

func TestUpgradeBackfillsExistingReceiptsAndUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v2.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(migration + indexerRequestsMigration + `
		INSERT INTO jobs(movie,state,submission_key,release,receipt,failure,due)
		VALUES('tmdb:8','failed','original-key','fixture:original','original-receipt','individual_release',0);
		INSERT INTO reservations(job,submission_key,day) VALUES(1,'original-key','2026-12-07');
		PRAGMA user_version=2;
	`)
	closeErr := db.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("create v2: %v %v", err, closeErr)
	}
	s, err := Open(bg, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	j, _, attempts, err := s.DetailWithAttempts(bg, 1)
	if err != nil || j.State != Failed || len(attempts) != 1 || attempts[0].Receipt != "original-receipt" || !attempts[0].Failed {
		t.Fatalf("migration: %+v %+v %v", j, attempts, err)
	}
	n, err := s.ReservationsUsed(bg, "2026-12-07")
	if err != nil || n != 1 {
		t.Fatalf("migrated usage=%d err=%v", n, err)
	}
}
