package autopilot

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestKingdomReviewSurvivesReopenAndDoesNotConfigureRuntime(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "autopilot.sqlite")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	plan := KingdomPlan{Mode: "autopilot", Storage: "hybrid", Library: "migrate", Discovery: "lists"}
	want, saveErr := s.SaveKingdomReview(ctx, plan, time.Unix(10, 0))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if saveErr != nil || want.Revision == "" {
		t.Fatalf("save: %+v %v", want, saveErr)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.KingdomReview(ctx)
	if err != nil || got == nil || *got != want {
		t.Fatalf("review after reopen: %+v %v", got, err)
	}
	if set, err := s.Settings(ctx); err != nil || set.Mode != Shadow {
		t.Fatalf("review changed runtime settings: %+v %v", set, err)
	}
}
