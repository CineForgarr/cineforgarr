package health

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

func issue(key string, sev Severity, facts ...string) Issue {
	return Issue{Key: key, Source: "doctor", Code: "c", Severity: sev, Title: key, Fingerprint: Fingerprint(facts...)}
}

// Acknowledging hides an issue only while it is unchanged; a material
// change resurfaces it, history keeps every acknowledgement, and the store
// survives a reopen.
func TestAcknowledgementHidesUntilMaterialChange(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "health.sqlite")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	cur := []Issue{issue("doctor:a", Warning, "3"), issue("queue:b", Critical, "x"), issue("indexer:c", Info, "cool")}
	v, err := s.View(ctx, cur, t0)
	if err != nil || len(v.Active) != 3 || v.Active[0].Key != "queue:b" || v.Active[2].Key != "indexer:c" {
		t.Fatalf("initial view: %+v %v", v.Active, err)
	}

	// Stale or unknown acknowledgements are refused.
	if err := s.Acknowledge(ctx, cur, "doctor:a", Fingerprint("2"), "owner", t0); !errors.Is(err, ErrStale) {
		t.Fatalf("stale ack: %v", err)
	}
	if err := s.Acknowledge(ctx, cur, "doctor:zzz", cur[0].Fingerprint, "owner", t0); !errors.Is(err, ErrUnknownIssue) {
		t.Fatalf("unknown ack: %v", err)
	}
	if err := s.Acknowledge(ctx, cur, "doctor:a", cur[0].Fingerprint, "", t0); err == nil {
		t.Fatal("anonymous ack accepted")
	}
	if err := s.Acknowledge(ctx, cur, "doctor:a", cur[0].Fingerprint, "owner", t0); err != nil {
		t.Fatal(err)
	}
	v, _ = s.View(ctx, cur, t0)
	if len(v.Active) != 2 || len(v.Acknowledged) != 1 || v.Acknowledged[0].Ack.By != "owner" || len(v.History) != 1 {
		t.Fatalf("after ack: %+v", v)
	}

	// Same facts after a restart: still acknowledged.
	s.Close()
	if s, err = Open(ctx, path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("database mode: %v %v", fi.Mode(), err)
	}
	v, _ = s.View(ctx, cur, t0.Add(time.Hour))
	if len(v.Acknowledged) != 1 {
		t.Fatal("acknowledgement lost on reopen")
	}

	// A material change (3 → 5 affected) resurfaces it, marked as changed.
	cur[0] = issue("doctor:a", Warning, "5")
	v, _ = s.View(ctx, cur, t0.Add(2*time.Hour))
	if len(v.Acknowledged) != 0 || len(v.Active) != 3 {
		t.Fatalf("changed issue stayed hidden: %+v", v)
	}
	for _, is := range v.Active {
		if is.Key == "doctor:a" && (!is.Changed || is.Ack == nil || is.Ack.Fingerprint != Fingerprint("3")) {
			t.Fatalf("changed issue not marked: %+v", is)
		}
	}

	// Acknowledging the new state hides it again; both acks stay in history.
	if err := s.Acknowledge(ctx, cur, "doctor:a", cur[0].Fingerprint, "owner", t0.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	v, _ = s.View(ctx, cur, t0.Add(3*time.Hour))
	if len(v.Acknowledged) != 1 || v.Acknowledged[0].Changed || len(v.History) != 2 || v.History[0].At != t0.Add(3*time.Hour).UnixMilli() {
		t.Fatalf("re-ack: %+v", v)
	}

	// A resolved issue simply disappears; its history remains.
	v, _ = s.View(ctx, cur[1:], t0.Add(4*time.Hour))
	if len(v.Acknowledged) != 0 || len(v.Active) != 2 || len(v.History) != 2 {
		t.Fatalf("resolved: %+v", v)
	}
}
