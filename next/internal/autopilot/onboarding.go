package autopilot

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// KingdomPlan records setup intent, not live integration configuration. It
// contains no credentials, URLs, or filesystem paths.
type KingdomPlan struct {
	Mode              string `json:"mode"`
	Storage           string `json:"storage"`
	Library           string `json:"library"`
	Discovery         string `json:"discovery"`
	MoviesStorage     string `json:"movies_storage,omitempty"`
	TelevisionStorage string `json:"television_storage,omitempty"`
}

func (p KingdomPlan) TargetMode() Mode {
	switch p.Mode {
	case "manual":
		return Off
	case "assisted":
		return Assisted
	case "autopilot":
		return Autonomous
	default:
		return ""
	}
}

func (p KingdomPlan) Validate() error {
	if !p.TargetMode().Valid() {
		return errors.New("choose Manual, Assisted or Autopilot")
	}
	switch p.Storage {
	case "virtual", "physical", "hybrid", "later":
	default:
		return errors.New("choose virtual, physical, hybrid or configure later")
	}
	if p.MoviesStorage != "" || p.TelevisionStorage != "" {
		if p.Storage != "hybrid" || !libraryStorage(p.MoviesStorage) || !libraryStorage(p.TelevisionStorage) || p.MoviesStorage == p.TelevisionStorage {
			return errors.New("hybrid setup needs one virtual and one physical library")
		}
	}
	if p.Library != "fresh" && p.Library != "migrate" && p.Library != "later" {
		return errors.New("choose a library starting point")
	}
	if p.Discovery != "lists" && p.Discovery != "later" {
		return errors.New("choose local lists or configure discovery later")
	}
	return nil
}

func libraryStorage(mode string) bool { return mode == "virtual" || mode == "physical" }

type KingdomReview struct {
	Plan         KingdomPlan `json:"plan"`
	Revision     string      `json:"revision"`
	ReviewedAt   int64       `json:"reviewed_at"`
	ConfigDigest string      `json:"config_digest,omitempty"`
}

// SaveKingdomReview persists a review without changing automation, scheduler
// settings, catalog state or integrations.
func (s *Store) SaveKingdomReview(ctx context.Context, plan KingdomPlan, now time.Time) (KingdomReview, error) {
	return s.SaveBoundKingdomReview(ctx, plan, "", now)
}

func (s *Store) SaveBoundKingdomReview(ctx context.Context, plan KingdomPlan, configDigest string, now time.Time) (KingdomReview, error) {
	if err := plan.Validate(); err != nil {
		return KingdomReview{}, err
	}
	review := KingdomReview{Plan: plan, Revision: rand.Text(), ReviewedAt: now.UnixMilli(), ConfigDigest: configDigest}
	b, err := json.Marshal(review)
	if err != nil {
		return KingdomReview{}, err
	}
	return review, s.set(ctx, "kingdom_review", string(b))
}

func (s *Store) KingdomReview(ctx context.Context) (*KingdomReview, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE name='kingdom_review'").Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var review KingdomReview
	if err := json.Unmarshal([]byte(raw), &review); err != nil {
		return nil, err
	}
	if err := review.Plan.Validate(); err != nil {
		return nil, err
	}
	return &review, nil
}

func (s *Store) InvalidateKingdomReview(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM settings WHERE name='kingdom_review'")
	return err
}
