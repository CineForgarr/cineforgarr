package acquire

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

var ErrEpisodeIneligible = errors.New("episode not eligible for acquisition claim")

// ObserveEpisodeAvailability stores an explicit availability observer report.
// No provider receipt or missing listing may call this with verified_absent.
func (s *Store) ObserveEpisodeAvailability(ctx context.Context, episodeID int64, a television.Availability, at time.Time) error {
	if !television.ValidID(episodeID) {
		return television.ErrInvalidMetadata
	}
	switch a {
	case television.Unobserved, television.Absent, television.Available, television.Unavailable:
	default:
		return television.ErrInvalidMetadata
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO tv_availability(episode_id,state,observed_at) VALUES(?,?,?)
		ON CONFLICT(episode_id) DO UPDATE SET state=excluded.state,observed_at=excluded.observed_at
		WHERE excluded.observed_at >= observed_at`, episodeID, a, at.UnixMilli())
	return err
}

// ReserveTVBatch is an all-or-nothing claim for an individual episode or a
// bounded same-season target set. This grants no external submission authority.
func (s *Store) ReserveTVBatch(ctx context.Context, series int64, season int, episodes []int64, at time.Time) (int64, error) {
	return s.reserveTVBatch(ctx, series, season, episodes, "", release.Candidate{}, at)
}

// ReserveOperatorTV makes the scheduler handoff atomic with the episode
// claims. No external write is allowed until SubmitTV records its own claim.
func (s *Store) ReserveOperatorTV(ctx context.Context, series int64, season int, episodes []int64, ref string, candidate release.Candidate, at time.Time) (int64, error) {
	if !ValidReleaseReference(ref) || len(candidate.Title) > 300 {
		return 0, television.ErrInvalidManifest
	}
	return s.reserveTVBatch(ctx, series, season, episodes, ref, candidate, at)
}

func (s *Store) reserveTVBatch(ctx context.Context, series int64, season int, episodes []int64, ref string, candidate release.Candidate, at time.Time) (int64, error) {
	if !television.ValidID(series) || season < 0 || season > 999 || len(episodes) == 0 || len(episodes) > 200 {
		return 0, television.ErrInvalidMetadata
	}
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var text string
		if err := tx.QueryRowContext(ctx, "SELECT monitor FROM tv_series WHERE tmdb_id=?", series).Scan(&text); err != nil {
			return err
		}
		var m television.Monitoring
		if err := json.Unmarshal([]byte(text), &m); err != nil || m.Validate() != nil {
			return television.ErrInvalidMonitoring
		}
		// A release that definitively failed is refused before any batch is
		// reserved, not only at submission claim (where it would stall).
		if ref != "" {
			if err := releaseCooling(ctx, tx, ref, at); err != nil {
				return err
			}
		}
		seen := map[int64]bool{}
		for _, episodeID := range episodes {
			if !television.ValidID(episodeID) || seen[episodeID] {
				return television.ErrInvalidMetadata
			}
			seen[episodeID] = true
			if err := checkTVEligibility(ctx, tx, m, series, season, episodeID, 0, at); err != nil {
				return err
			}
		}
		row, err := tx.ExecContext(ctx, "INSERT INTO tv_batches(series,season,created_at) VALUES(?,?,?)", series, season, at.UnixMilli())
		if err != nil {
			return err
		}
		id, err = row.LastInsertId()
		if err != nil {
			return err
		}
		for _, episodeID := range episodes {
			if _, err := tx.ExecContext(ctx, "INSERT INTO tv_batch_members(batch,episode_id,state) VALUES(?,?,'reserved')", id, episodeID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO tv_episode_claims(episode_id,batch) VALUES(?,?)", episodeID, id); err != nil {
				return err
			}
		}
		if ref != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE tv_batches SET release_title=?,advertised_resolution=?,advertised_source=? WHERE id=?`,
				candidate.Title, candidate.Quality.Value, candidate.Source.Value, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO operator_tv_work(batch,release_ref,due) VALUES(?,?,?)`, id, ref, at.UnixMilli()); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func checkTVEligibility(ctx context.Context, tx *sql.Tx, m television.Monitoring, series int64, season int, epID, ownBatch int64, at time.Time) error {
	if err := tvStorageIncidentGuard(ctx, tx, series); err != nil {
		return err
	}
	e := television.Episode{ID: epID}
	var observed int64
	var availability television.Availability
	var blocked bool
	err := tx.QueryRowContext(ctx, `SELECT e.season,e.episode,e.air_date,coalesce(a.state,'unobserved'),
		coalesce(a.observed_at,0), EXISTS(SELECT 1 FROM tv_episode_claims WHERE episode_id=e.episode_id AND batch<>?)
			OR EXISTS(SELECT 1 FROM tv_episode_active WHERE episode_id=e.episode_id)
		FROM tv_episodes e LEFT JOIN tv_availability a ON a.episode_id=e.episode_id
		WHERE e.episode_id=? AND e.Series=? AND e.season=?`, ownBatch, epID, series, season).
		Scan(&e.Season, &e.Episode, &e.AirDate, &availability, &observed, &blocked)
	if errors.Is(err, sql.ErrNoRows) || blocked {
		return ErrEpisodeIneligible
	}
	if err != nil {
		return err
	}
	if observed < at.Add(-24*time.Hour).UnixMilli() || observed > at.UnixMilli() {
		availability = television.Unobserved
	}
	if d := m.Decide(e, availability, at); !d.Eligible {
		return fmt.Errorf("%w: %s", ErrEpisodeIneligible, d.Reason)
	}
	return nil
}

func recheckTVBatch(ctx context.Context, tx *sql.Tx, batch int64, at time.Time) error {
	var series int64
	var season int
	var rule, purpose string
	if err := tx.QueryRowContext(ctx, `SELECT b.series,b.season,s.monitor,b.purpose FROM tv_batches b
		JOIN tv_series s ON s.tmdb_id=b.series WHERE b.id=?`, batch).Scan(&series, &season, &rule, &purpose); err != nil {
		return err
	}
	var m television.Monitoring
	if err := json.Unmarshal([]byte(rule), &m); err != nil || m.Validate() != nil {
		return television.ErrInvalidMonitoring
	}
	members, err := readTVBatch(ctx, tx, batch)
	if err != nil {
		return err
	}
	if len(members) == 0 {
		return ErrTVSubmissionDeferred
	}
	for _, ep := range members {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tv_episode_claims WHERE episode_id=? AND batch=?)`,
			ep.EpisodeID, batch).Scan(&exists); err != nil {
			return err
		}
		if !exists || ep.State != "reserved" {
			return ErrTVSubmissionDeferred
		}
		if purpose == "upgrade" {
			if err := checkTVUpgradeEligibility(ctx, tx, m, series, season, ep.EpisodeID, batch, at); err != nil {
				return err
			}
			continue
		}
		if err := checkTVEligibility(ctx, tx, m, series, season, ep.EpisodeID, batch, at); err != nil {
			return err
		}
	}
	return nil
}

// ApplyTVManifest persists exact materialized assets without claiming they
// are imported. A complete clean manifest may free uncovered claims for
// individually planned fallback. Contradictions leave the transaction intact.
func (s *Store) ApplyTVManifest(ctx context.Context, batch int64, manifest television.Manifest) (television.CoveragePlan, error) {
	return s.applyTVManifest(ctx, batch, "", manifest)
}

// ApplyTVReceiptManifest requires exact backend receipt correlation for a
// submitted TV batch, before considering any previously observed files.
func (s *Store) ApplyTVReceiptManifest(ctx context.Context, batch int64, receipt string, manifest television.Manifest) (television.CoveragePlan, error) {
	if receipt == "" {
		return television.CoveragePlan{}, television.ErrInvalidManifest
	}
	return s.applyTVManifest(ctx, batch, receipt, manifest)
}

func (s *Store) applyTVManifest(ctx context.Context, batch int64, receipt string, manifest television.Manifest) (plan television.CoveragePlan, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		x, err := scanTVSubmission(tx.QueryRowContext(ctx, "SELECT "+tvSubmissionFields+" FROM tv_submissions WHERE batch=?", batch))
		switch {
		case err == nil && (x.State != Accepted || receipt == "" || x.Receipt != receipt):
			return television.ErrIdentityConflict
		case errors.Is(err, sql.ErrNoRows) && receipt != "":
			return television.ErrIdentityConflict
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return err
		}
		var series int64
		var season int
		var closed, purpose string
		if err := tx.QueryRowContext(ctx, "SELECT series,season,closed,purpose FROM tv_batches WHERE id=?", batch).Scan(&series, &season, &closed, &purpose); err != nil {
			return err
		}
		if closed != "" {
			return television.ErrIdentityConflict
		}
		members, err := readTVBatch(ctx, tx, batch)
		if err != nil {
			return err
		}
		ids := make([]int64, 0, len(members))
		for _, ep := range members {
			ids = append(ids, ep.EpisodeID)
		}
		tolerated, err := seasonEpisodeIDs(ctx, tx, series, season)
		if err != nil {
			return err
		}
		plan, err = television.PlanCoverageWithin(series, ids, tolerated, manifest)
		if err != nil {
			return err
		}
		if purpose == "upgrade" && receipt != "" {
			if !manifest.Complete || !manifest.MountAvailable {
				return ErrUpgradePartition
			}
			if !plan.Complete {
				return ErrUpgradePartition
			}
			for _, file := range plan.Files {
				// Check the partition before changing any associations. A
				// replacement may not mix targeted and protected episodes.
				allTarget := true
				for _, id := range file.EpisodeIDs {
					allTarget = allTarget && slices.Contains(ids, id)
				}
				if !allTarget {
					return ErrUpgradePartition
				}
			}
		}
		for _, member := range members {
			if slices.Contains(plan.Confirmed, member.EpisodeID) && member.State == "missing_from_manifest" {
				return television.ErrIdentityConflict // the claim may already belong to a fallback batch
			}
			if slices.Contains(plan.Missing, member.EpisodeID) && (member.State == "materialized" || member.State == "imported") {
				return television.ErrIdentityConflict
			}
		}
		for _, file := range plan.Files {
			if err := bindTVFile(ctx, tx, batch, file); err != nil {
				return err
			}
		}
		for _, id := range plan.Missing {
			if _, err := tx.ExecContext(ctx, `UPDATE tv_batch_members SET state='missing_from_manifest' WHERE batch=? AND episode_id=? AND state='reserved'`, batch, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM tv_episode_claims WHERE episode_id=? AND batch=?`, id, batch); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return television.CoveragePlan{}, err
	}
	return
}

func bindTVFile(ctx context.Context, tx *sql.Tx, batch int64, file television.FileEvidence) error {
	r, err := tx.ExecContext(ctx, `INSERT INTO tv_files(asset_ref,storage_id,batch,release_title,advertised_resolution,advertised_source)
		SELECT ?,?,id,release_title,advertised_resolution,advertised_source FROM tv_batches WHERE id=?
		ON CONFLICT(asset_ref) DO UPDATE SET batch=excluded.batch WHERE batch=excluded.batch AND storage_id=excluded.storage_id`,
		file.AssetRef, file.StorageID, batch)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n != 1 {
		return errors.Join(television.ErrIdentityConflict, err)
	}
	// Existing associations must remain identical on fixture replay.
	var prior int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM tv_file_episodes WHERE asset_ref=?", file.AssetRef).Scan(&prior); err != nil {
		return err
	}
	if prior != 0 && prior != len(file.EpisodeIDs) {
		return television.ErrIdentityConflict
	}
	for _, id := range file.EpisodeIDs {
		if prior != 0 {
			var same bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM tv_file_episodes WHERE episode_id=? AND asset_ref=?)",
				id, file.AssetRef).Scan(&same); err != nil {
				return err
			}
			if !same {
				return television.ErrIdentityConflict
			}
		} else if _, err := tx.ExecContext(ctx, "INSERT INTO tv_file_episodes(episode_id,asset_ref) VALUES(?,?)", id, file.AssetRef); err != nil {
			return err
		}
		r, err := tx.ExecContext(ctx, `UPDATE tv_batch_members SET state='materialized' WHERE batch=? AND episode_id=? AND state='reserved'`, batch, id)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 1 {
			if err := tvHistory(ctx, tx, id, batch, "materialized", file.AssetRef, ""); err != nil {
				return err
			}
		}
	}
	return nil
}

type TVBatchMember struct {
	EpisodeID int64  `json:"episode_id"`
	State     string `json:"state"`
}

func readTVBatch(ctx context.Context, r eventReader, batch int64) ([]TVBatchMember, error) {
	rows, err := r.QueryContext(ctx, `SELECT episode_id,state FROM tv_batch_members WHERE batch=? ORDER BY episode_id`, batch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []TVBatchMember
	for rows.Next() {
		var ep TVBatchMember
		if err := rows.Scan(&ep.EpisodeID, &ep.State); err != nil {
			return nil, err
		}
		result = append(result, ep)
	}
	return result, rows.Err()
}

func (s *Store) TVBatch(ctx context.Context, batch int64) ([]TVBatchMember, error) {
	return readTVBatch(ctx, s.db, batch)
}
