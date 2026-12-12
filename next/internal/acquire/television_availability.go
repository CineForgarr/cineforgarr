package acquire

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

// AssetCheck is a bounded observation of one published asset. A check must
// never read the full media file.
type AssetCheck string

const (
	AssetAvailable        AssetCheck = "available"
	AssetMissing          AssetCheck = "missing"
	AssetMountUnavailable AssetCheck = "mount_unavailable"
	AssetUnknown          AssetCheck = "unknown"
)

type AvailabilityProbe interface {
	CheckAsset(ctx context.Context, asset, storageID string) (AssetCheck, error)
}

type AvailabilityPolicy struct {
	// Root limits observations to one binding and keeps incidents separate
	// from other roots. Empty retains the legacy, whole-library policy.
	Root string
	// A pass is systemic when any mount is unavailable or when at least
	// SystemicMinimum assets are missing and they make up SystemicRatio of
	// all checked assets. Defaults: 3 and 0.5.
	SystemicMinimum int
	SystemicRatio   float64
	MaxAssets       int
}

type AvailabilityReport struct {
	Checked          int      `json:"checked"`
	Available        int      `json:"available"`
	Missing          []string `json:"missing,omitempty"`
	MountUnavailable int      `json:"mount_unavailable"`
	Unknown          int      `json:"unknown"`
	Systemic         bool     `json:"systemic_incident"`
	IncidentClosed   bool     `json:"incident_closed,omitempty"`
	Reason           string   `json:"reason"`
}

// ReconcileTVAvailability checks active TV assets. Individual confirmed
// missing assets lose their active association so the episode becomes
// eligible again. A systemic pass opens one correlated storage incident,
// marks nothing missing, and suspends all new claims until a clean pass.
func (s *Store) ReconcileTVAvailability(ctx context.Context, probe AvailabilityProbe, p AvailabilityPolicy, at time.Time) (AvailabilityReport, error) {
	if probe == nil {
		return AvailabilityReport{}, errors.New("availability probe required")
	}
	p = normalizePolicy(p)
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT a.asset_ref,f.storage_id FROM tv_episode_active a
		JOIN tv_files f ON f.asset_ref=a.asset_ref JOIN tv_batches b ON b.id=f.batch JOIN tv_series s ON s.tmdb_id=b.series
		WHERE (?='' OR s.root_key=?)
		AND NOT EXISTS(SELECT 1 FROM tv_batch_members m JOIN tv_batches u ON u.id=m.batch JOIN operator_tv_work w ON w.batch=u.id
		  WHERE m.episode_id=a.episode_id AND m.state='materialized' AND u.purpose='upgrade' AND w.state IN ('pending','intervention'))
		ORDER BY a.asset_ref LIMIT ?`, p.Root, p.Root, p.MaxAssets)
	if err != nil {
		return AvailabilityReport{}, err
	}
	var assets []assetRow
	for rows.Next() {
		var a assetRow
		if err := rows.Scan(&a.ref, &a.storage); err != nil {
			rows.Close()
			return AvailabilityReport{}, err
		}
		assets = append(assets, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return AvailabilityReport{}, err
	}
	results, report := classifyAssets(ctx, probe, assets, p)
	missing := len(report.Missing)
	err = s.tx(ctx, func(tx *sql.Tx) error {
		now := at.UnixMilli()
		if err := applyIncident(ctx, tx, &report, missing, now, p.Root, "series"); err != nil {
			return err
		}
		if report.Systemic {
			for ref, c := range results {
				if c == AssetAvailable || c == AssetUnknown {
					continue
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO tv_availability(episode_id,state,observed_at)
					SELECT episode_id,'storage_unavailable',? FROM tv_episode_active WHERE asset_ref=? AND true
					ON CONFLICT(episode_id) DO UPDATE SET state=excluded.state,observed_at=excluded.observed_at`, now, ref); err != nil {
					return err
				}
			}
			return nil
		}
		for ref, c := range results {
			switch c {
			case AssetAvailable:
				if _, err := tx.ExecContext(ctx, `INSERT INTO tv_availability(episode_id,state,observed_at)
					SELECT episode_id,'available',? FROM tv_episode_active WHERE asset_ref=? AND true
					ON CONFLICT(episode_id) DO UPDATE SET state=excluded.state,observed_at=excluded.observed_at`, now, ref); err != nil {
					return err
				}
			case AssetMissing:
				eps, err := activeEpisodes(ctx, tx, ref)
				if err != nil {
					return err
				}
				for _, ep := range eps {
					if _, err := tx.ExecContext(ctx, "DELETE FROM tv_episode_active WHERE episode_id=? AND asset_ref=?", ep, ref); err != nil {
						return err
					}
					if _, err := tx.ExecContext(ctx, `INSERT INTO tv_availability(episode_id,state,observed_at) VALUES(?,?,?)
						ON CONFLICT(episode_id) DO UPDATE SET state=excluded.state,observed_at=excluded.observed_at`, ep, television.Absent, now); err != nil {
						return err
					}
					if err := tvHistory(ctx, tx, ep, 0, "asset_missing", ref, "confirmed_missing_while_storage_healthy"); err != nil {
						return err
					}
				}
				if _, err := tx.ExecContext(ctx, "UPDATE tv_files SET lifecycle='missing' WHERE asset_ref=?", ref); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return AvailabilityReport{}, err
	}
	return report, nil
}

type assetRow struct{ ref, storage string }

func normalizePolicy(p AvailabilityPolicy) AvailabilityPolicy {
	if p.SystemicMinimum <= 0 {
		p.SystemicMinimum = 3
	}
	if p.SystemicRatio <= 0 || p.SystemicRatio > 1 {
		p.SystemicRatio = 0.5
	}
	if p.MaxAssets <= 0 || p.MaxAssets > 5000 {
		p.MaxAssets = 500
	}
	return p
}

// classifyAssets probes each asset once; probe errors count as unknown, never
// as missing. A pass is systemic on any mount outage or mass disappearance.
func classifyAssets(ctx context.Context, probe AvailabilityProbe, assets []assetRow, p AvailabilityPolicy) (map[string]AssetCheck, AvailabilityReport) {
	results := make(map[string]AssetCheck, len(assets))
	var report AvailabilityReport
	for _, a := range assets {
		c, err := probe.CheckAsset(ctx, a.ref, a.storage)
		if err != nil {
			c = AssetUnknown
		}
		results[a.ref] = c
		report.Checked++
		switch c {
		case AssetAvailable:
			report.Available++
		case AssetMissing:
			report.Missing = append(report.Missing, a.ref)
		case AssetMountUnavailable:
			report.MountUnavailable++
		default:
			report.Unknown++
		}
	}
	missing := len(report.Missing)
	report.Systemic = report.MountUnavailable > 0 ||
		(missing >= p.SystemicMinimum && float64(missing) >= p.SystemicRatio*float64(report.Checked))
	return results, report
}

// applyIncident opens (or extends) the single storage incident for a
// systemic pass and closes it after a clean one.
func applyIncident(ctx context.Context, tx *sql.Tx, report *AvailabilityReport, missing int, now int64, root, media string) error {
	if root == "" {
		media = ""
	}
	if report.Systemic {
		report.Reason = "systemic_storage_failure"
		if report.MountUnavailable > 0 {
			report.Reason = "mount_unavailable"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO storage_incidents(opened_at,reason,affected,root_key,media)
			VALUES(?,?,?,?,?) ON CONFLICT(root_key,media) WHERE closed_at IS NULL DO UPDATE SET affected=max(affected,excluded.affected)`,
			now, report.Reason, report.MountUnavailable+missing, root, media); err != nil {
			return err
		}
		return nil
	}
	if report.Checked == 0 {
		report.Reason = "no_active_assets"
		return nil
	}
	r, err := tx.ExecContext(ctx, "UPDATE storage_incidents SET closed_at=? WHERE closed_at IS NULL AND root_key=? AND media=?", now, root, media)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n > 0 {
		report.IncidentClosed = true
	}
	report.Reason = "individual_assessment"
	return nil
}

func activeEpisodes(ctx context.Context, tx *sql.Tx, ref string) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, "SELECT episode_id FROM tv_episode_active WHERE asset_ref=? ORDER BY episode_id", ref)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

type StorageIncident struct {
	ID       int64  `json:"id"`
	OpenedAt int64  `json:"opened_at"`
	ClosedAt int64  `json:"closed_at,omitempty"`
	Reason   string `json:"reason"`
	Affected int    `json:"affected"`
}

func (s *Store) StorageIncidents(ctx context.Context, limit int) ([]StorageIncident, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,opened_at,coalesce(closed_at,0),reason,affected FROM storage_incidents ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StorageIncident
	for rows.Next() {
		var i StorageIncident
		if err := rows.Scan(&i.ID, &i.OpenedAt, &i.ClosedAt, &i.Reason, &i.Affected); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// SeasonStates derives season planning input from monitoring, availability
// and the asset ledger. UpgradeEligible requires verified quality below the
// series profile cutoff; it is advisory until a candidate is evaluated.
func (s *Store) SeasonStates(ctx context.Context, series int64, season int, at time.Time) ([]television.EpisodeState, error) {
	var out []television.EpisodeState
	err := s.tx(ctx, func(tx *sql.Tx) error {
		m, key, err := seriesRule(ctx, tx, series)
		if err != nil {
			return err
		}
		ids, err := seasonEpisodeIDs(ctx, tx, series, season)
		if err != nil {
			return err
		}
		var cutoff int = -1
		tiers := map[string]int{}
		if key != "" {
			p, err := loadProfile(ctx, tx, key)
			if err != nil {
				return err
			}
			for i, q := range p.Selection.QualityFallback {
				tiers[q] = i
				if p.AllowUpgrades && q == p.UpgradeCutoff {
					cutoff = i
				}
			}
		}
		today := at.UTC().Format(time.DateOnly)
		for _, id := range ids {
			st := television.EpisodeState{ID: id}
			var air string
			if err := tx.QueryRowContext(ctx, `SELECT air_date,EXISTS(SELECT 1 FROM tv_episode_claims WHERE episode_id=?) FROM tv_episodes WHERE episode_id=?`,
				id, id).Scan(&air, &st.Claimed); err != nil {
				return err
			}
			st.Aired = air != "" && air <= today
			_, verified, _, _, _, err := currentTVAsset(ctx, tx, id)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				st.Missing = checkTVEligibility(ctx, tx, m, series, season, id, 0, at) == nil
			case err != nil:
				return err
			default:
				st.HasActiveAsset = true
				if tier, ok := tiers[verified]; ok && cutoff >= 0 && tier > cutoff {
					st.UpgradeEligible = checkTVUpgradeEligibility(ctx, tx, m, series, season, id, 0, at) == nil
				}
			}
			out = append(out, st)
		}
		return nil
	})
	return out, err
}

// ReconcileMovieAvailability applies the same outage-safe classification to
// active movie assets. A confirmed missing asset (storage healthy) loses its
// active association, which permits an explicit re-request.
func (s *Store) ReconcileMovieAvailability(ctx context.Context, probe AvailabilityProbe, p AvailabilityPolicy, at time.Time) (AvailabilityReport, error) {
	if probe == nil {
		return AvailabilityReport{}, errors.New("availability probe required")
	}
	p = normalizePolicy(p)
	rows, err := s.db.QueryContext(ctx, `SELECT a.asset_reference FROM movie_active a JOIN movie_records r ON r.tmdb_id=a.tmdb_id
		WHERE (?='' OR r.root_key=?)
		AND NOT EXISTS(SELECT 1 FROM movie_generations g JOIN jobs j ON j.id=g.job
		  WHERE g.replaces_asset=a.asset_reference AND j.state IN ('backend_ready','requires_intervention'))
		ORDER BY a.asset_reference LIMIT ?`, p.Root, p.Root, p.MaxAssets)
	if err != nil {
		return AvailabilityReport{}, err
	}
	var assets []assetRow
	for rows.Next() {
		var a assetRow
		if err := rows.Scan(&a.ref); err != nil {
			rows.Close()
			return AvailabilityReport{}, err
		}
		assets = append(assets, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return AvailabilityReport{}, err
	}
	results, report := classifyAssets(ctx, probe, assets, p)
	err = s.tx(ctx, func(tx *sql.Tx) error {
		now := at.UnixMilli()
		if err := applyIncident(ctx, tx, &report, len(report.Missing), now, p.Root, "movie"); err != nil {
			return err
		}
		for ref, c := range results {
			state := ""
			switch {
			case c == AssetAvailable:
				state = "available"
			case report.Systemic && (c == AssetMissing || c == AssetMountUnavailable):
				state = "storage_unavailable"
			case !report.Systemic && c == AssetMissing:
				state = "missing"
			}
			if state == "" {
				continue
			}
			if _, err := tx.ExecContext(ctx, "UPDATE movie_assets SET availability=?,availability_at=? WHERE asset_reference=?", state, now, ref); err != nil {
				return err
			}
			if state != "missing" {
				continue
			}
			var id int64
			if err := tx.QueryRowContext(ctx, "SELECT tmdb_id FROM movie_active WHERE asset_reference=?", ref).Scan(&id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM movie_active WHERE asset_reference=?", ref); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE movie_assets SET lifecycle='missing' WHERE asset_reference=?", ref); err != nil {
				return err
			}
			if err := movieHistory(ctx, tx, id, 0, "asset_missing", ref, "confirmed_missing_while_storage_healthy", at); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return AvailabilityReport{}, err
	}
	return report, nil
}
