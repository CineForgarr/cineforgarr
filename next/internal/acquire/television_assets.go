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

var (
	ErrStorageIncident  = errors.New("storage incident open: new acquisition claims are suspended")
	ErrReleaseCooldown  = errors.New("release is cooling down after a definitive failure")
	ErrBatchActive      = errors.New("television batch has an active or ambiguous submission")
	ErrUpgradePartition = errors.New("replacement files do not match the complete targeted episode groups")
)

// DefaultReleaseCooldown applies after a definitive release failure.
const DefaultReleaseCooldown = 7 * 24 * time.Hour

type TVPublicationProbe interface {
	ConfirmStorageFile(context.Context, string, string) error
}

// TVReplacementProbe additionally confirms persisted verification evidence
// for a replacement asset. Upgrade batches require it before activation.
type TVReplacementProbe interface {
	TVPublicationProbe
	ReplacementVerified(context.Context, string) error
}

type TVImportResult struct {
	Activated []int64 `json:"activated_episodes"`
	// Superseded lists prior assets with no remaining active episode. The
	// caller may retire their library links; the store never touches files.
	Superseded []string `json:"superseded_assets,omitempty"`
}

func tvHistory(ctx context.Context, tx *sql.Tx, episode, batch int64, kind, asset, detail string) error {
	var b any
	if batch > 0 {
		b = batch
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO tv_episode_history(episode_id,at,kind,batch,asset_ref,detail)
		VALUES(?,?,?,?,?,?)`, episode, time.Now().UnixMilli(), kind, b, asset, detail)
	return err
}

func storageIncidentGuard(ctx context.Context, tx *sql.Tx, root string) error {
	var open bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM storage_incidents WHERE closed_at IS NULL
		AND root_key IN ('',?))`, root).Scan(&open); err != nil {
		return err
	}
	if open {
		return ErrStorageIncident
	}
	return nil
}

func tvStorageIncidentGuard(ctx context.Context, tx *sql.Tx, series int64) error {
	var root string
	if err := tx.QueryRowContext(ctx, "SELECT root_key FROM tv_series WHERE tmdb_id=?", series).Scan(&root); err != nil {
		return err
	}
	return storageIncidentGuard(ctx, tx, root)
}

func seasonEpisodeIDs(ctx context.Context, tx *sql.Tx, series int64, season int) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, "SELECT episode_id FROM tv_episodes WHERE series=? AND season=? ORDER BY episode", series, season)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ConfirmTVImport advances all episode associations for a single exact file
// after the publication manager confirms its owned library path.
func (s *Store) ConfirmTVImport(ctx context.Context, batch int64, asset string, probe TVPublicationProbe, now time.Time) error {
	_, err := s.ConfirmTVImportDetailed(ctx, batch, asset, probe, now)
	return err
}

// ConfirmTVImportDetailed activates the file for its batch episodes. For an
// upgrade batch it requires replacement verification evidence, switches the
// per-episode active association, and reports prior assets that no longer
// cover any active episode. The prior asset stays active for episodes the
// replacement does not cover.
func (s *Store) ConfirmTVImportDetailed(ctx context.Context, batch int64, asset string, probe TVPublicationProbe, now time.Time) (TVImportResult, error) {
	var result TVImportResult
	if probe == nil || asset == "" {
		return result, television.ErrInvalidManifest
	}
	var storageID, purpose string
	if err := s.db.QueryRowContext(ctx, `SELECT f.storage_id,b.purpose FROM tv_files f JOIN tv_batches b ON b.id=f.batch
		WHERE f.batch=? AND f.asset_ref=?`, batch, asset).Scan(&storageID, &purpose); err != nil {
		return result, err
	}
	if err := probe.ConfirmStorageFile(ctx, asset, storageID); err != nil {
		return result, err
	}
	if purpose == "upgrade" {
		rp, ok := probe.(TVReplacementProbe)
		if !ok {
			return result, fmt.Errorf("%w: replacement verification probe required", television.ErrInvalidManifest)
		}
		if err := rp.ReplacementVerified(ctx, asset); err != nil {
			return result, err
		}
	}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `UPDATE tv_files SET imported_at=coalesce(imported_at,?),lifecycle='imported'
			WHERE batch=? AND asset_ref=? AND storage_id=? AND lifecycle IN ('materialized','imported')`, now.UnixMilli(), batch, asset, storageID)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			return errors.Join(television.ErrIdentityConflict, err)
		}
		rows, err := tx.QueryContext(ctx, `SELECT m.episode_id FROM tv_batch_members m JOIN tv_file_episodes fe
			ON fe.episode_id=m.episode_id AND fe.asset_ref=? WHERE m.batch=? AND m.state='materialized' ORDER BY m.episode_id`, asset, batch)
		if err != nil {
			return err
		}
		var episodes []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			episodes = append(episodes, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		prior := map[string]bool{}
		for _, ep := range episodes {
			var current string
			err := tx.QueryRowContext(ctx, "SELECT asset_ref FROM tv_episode_active WHERE episode_id=?", ep).Scan(&current)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				if _, err := tx.ExecContext(ctx, "INSERT INTO tv_episode_active(episode_id,asset_ref,activated_at) VALUES(?,?,?)", ep, asset, now.UnixMilli()); err != nil {
					return err
				}
				if err := tvHistory(ctx, tx, ep, batch, "imported", asset, ""); err != nil {
					return err
				}
			case err != nil:
				return err
			case current == asset:
			case purpose != "upgrade":
				return television.ErrIdentityConflict
			default:
				if _, err := tx.ExecContext(ctx, "UPDATE tv_episode_active SET asset_ref=?,activated_at=? WHERE episode_id=?", asset, now.UnixMilli(), ep); err != nil {
					return err
				}
				prior[current] = true
				if err := tvHistory(ctx, tx, ep, batch, "replaced", asset, "previous="+current); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, "UPDATE tv_batch_members SET state='imported' WHERE batch=? AND episode_id=?", batch, ep); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM tv_episode_claims WHERE batch=? AND episode_id=?", batch, ep); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE tv_availability SET state='available',observed_at=? WHERE episode_id=?", now.UnixMilli(), ep); err != nil {
				return err
			}
			result.Activated = append(result.Activated, ep)
		}
		for old := range prior {
			var still bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM tv_episode_active WHERE asset_ref=?)", old).Scan(&still); err != nil {
				return err
			}
			if !still {
				if _, err := tx.ExecContext(ctx, "UPDATE tv_files SET lifecycle='superseded',superseded_by=? WHERE asset_ref=?", asset, old); err != nil {
					return err
				}
				result.Superseded = append(result.Superseded, old)
			}
		}
		slices.Sort(result.Superseded)
		return nil
	})
	if err != nil {
		return TVImportResult{}, err
	}
	return result, nil
}

// RecordTVAssetRetired records that the library link for a superseded asset
// was removed by the publication manager.
func (s *Store) RecordTVAssetRetired(ctx context.Context, asset string) error {
	r, err := s.db.ExecContext(ctx, `UPDATE tv_files SET lifecycle='retired' WHERE asset_ref=? AND lifecycle='superseded'
		AND NOT EXISTS(SELECT 1 FROM tv_episode_active WHERE asset_ref=?)`, asset, asset)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return television.ErrIdentityConflict
	}
	return nil
}

// SetSeriesProfile binds a stored quality profile and logical root key.
func (s *Store) SetSeriesProfile(ctx context.Context, series int64, profile, root string) error {
	if _, err := s.Profile(ctx, profile); err != nil {
		return err
	}
	if len(root) > 64 {
		return television.ErrInvalidMetadata
	}
	r, err := s.db.ExecContext(ctx, "UPDATE tv_series SET profile_key=?,root_key=? WHERE tmdb_id=?", profile, root, series)
	if err != nil {
		return rootBindingError(err)
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return sql.ErrNoRows
	}
	return nil
}

// RecordTVBatchCandidate records the advertised attributes of the release
// selected for a batch, before submission. Advertised quality remains
// distinct from verified quality.
func (s *Store) RecordTVBatchCandidate(ctx context.Context, batch int64, c release.Candidate) error {
	if len(c.Title) > 300 {
		return television.ErrInvalidMetadata
	}
	r, err := s.db.ExecContext(ctx, `UPDATE tv_batches SET release_title=?,advertised_resolution=?,advertised_source=?
		WHERE id=? AND NOT EXISTS(SELECT 1 FROM tv_submissions WHERE batch=?)`, c.Title, c.Quality.Value, c.Source.Value, batch, batch)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return ErrBatchActive
	}
	return nil
}

// RecordTVVerifiedQuality stores media-probe evidence for an exact asset.
func (s *Store) RecordTVVerifiedQuality(ctx context.Context, asset, resolution string, at time.Time) error {
	if q := release.QualityFromLabel(resolution); q.Evidence != release.Verified {
		return television.ErrInvalidMetadata
	}
	r, err := s.db.ExecContext(ctx, "UPDATE tv_files SET verified_resolution=?,verified_at=? WHERE asset_ref=?", resolution, at.UnixMilli(), asset)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return sql.ErrNoRows
	}
	return nil
}

func seriesRule(ctx context.Context, tx *sql.Tx, series int64) (television.Monitoring, string, error) {
	var text string
	var profile sql.NullString
	if err := tx.QueryRowContext(ctx, "SELECT monitor,profile_key FROM tv_series WHERE tmdb_id=?", series).Scan(&text, &profile); err != nil {
		return television.Monitoring{}, "", err
	}
	var m television.Monitoring
	if err := json.Unmarshal([]byte(text), &m); err != nil || m.Validate() != nil {
		return television.Monitoring{}, "", television.ErrInvalidMonitoring
	}
	return m, profile.String, nil
}

func loadProfile(ctx context.Context, tx *sql.Tx, key string) (release.Profile, error) {
	var definition string
	if err := tx.QueryRowContext(ctx, "SELECT definition FROM quality_profiles WHERE profile_key=?", key).Scan(&definition); err != nil {
		return release.Profile{}, err
	}
	var p release.Profile
	if err := json.Unmarshal([]byte(definition), &p); err != nil || p.Validate() != nil {
		return release.Profile{}, errors.New("invalid stored quality profile")
	}
	return p, nil
}

// currentTVAsset returns the active asset and its verified/advertised quality.
func currentTVAsset(ctx context.Context, tx *sql.Tx, ep int64) (asset, verified, advertised, availability string, observed int64, err error) {
	err = tx.QueryRowContext(ctx, `SELECT a.asset_ref,f.verified_resolution,f.advertised_resolution,
		coalesce(v.state,'unobserved'),coalesce(v.observed_at,0)
		FROM tv_episode_active a JOIN tv_files f ON f.asset_ref=a.asset_ref
		LEFT JOIN tv_availability v ON v.episode_id=a.episode_id WHERE a.episode_id=?`, ep).
		Scan(&asset, &verified, &advertised, &availability, &observed)
	return
}

func checkTVUpgradeEligibility(ctx context.Context, tx *sql.Tx, m television.Monitoring, series int64, season int, ep, ownBatch int64, at time.Time) error {
	if err := tvStorageIncidentGuard(ctx, tx, series); err != nil {
		return err
	}
	e := television.Episode{ID: ep}
	var claimed bool
	err := tx.QueryRowContext(ctx, `SELECT season,episode,air_date,
		EXISTS(SELECT 1 FROM tv_episode_claims WHERE episode_id=? AND batch<>?)
		FROM tv_episodes WHERE episode_id=? AND series=? AND season=?`, ep, ownBatch, ep, series, season).
		Scan(&e.Season, &e.Episode, &e.AirDate, &claimed)
	if errors.Is(err, sql.ErrNoRows) || claimed {
		return ErrEpisodeIneligible
	}
	if err != nil {
		return err
	}
	_, _, _, availability, observed, err := currentTVAsset(ctx, tx, ep)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: no_active_asset", ErrEpisodeIneligible)
	}
	if err != nil {
		return err
	}
	if availability != string(television.Available) || observed < at.Add(-24*time.Hour).UnixMilli() {
		return fmt.Errorf("%w: active_asset_not_recently_available", ErrEpisodeIneligible)
	}
	if d := m.Decide(e, television.Available, at); !d.Monitored {
		return fmt.Errorf("%w: %s", ErrEpisodeIneligible, d.Reason)
	}
	return nil
}

// TVUpgradeDecision explains per-episode upgrade eligibility.
type TVUpgradeDecision struct {
	EpisodeID int64  `json:"episode_id"`
	Asset     string `json:"active_asset,omitempty"`
	Eligible  bool   `json:"eligible"`
	Reason    string `json:"reason"`
}

func planTVUpgrade(ctx context.Context, tx *sql.Tx, m television.Monitoring, p release.Profile, series int64, season int, ep, own int64, c release.Candidate, at time.Time) (TVUpgradeDecision, error) {
	d := TVUpgradeDecision{EpisodeID: ep}
	if err := checkTVUpgradeEligibility(ctx, tx, m, series, season, ep, own, at); err != nil {
		if !errors.Is(err, ErrEpisodeIneligible) && !errors.Is(err, ErrStorageIncident) {
			return d, err
		}
		d.Reason = err.Error()
		return d, nil
	}
	asset, verified, _, _, _, err := currentTVAsset(ctx, tx, ep)
	if err != nil {
		return d, err
	}
	d.Asset = asset
	current := release.ExistingAsset{Available: true, Resolution: release.Attribute{Value: verified, Evidence: release.Unknown}}
	if verified != "" {
		current.Resolution.Evidence = release.Verified
	}
	plan, err := p.PlanUpgrade(current, c)
	if err != nil {
		return d, err
	}
	d.Eligible, d.Reason = plan.Eligible, plan.Reason
	return d, nil
}

// PlanTVUpgrade is read-only and explains, per episode, whether a candidate
// would be an eligible upgrade under the series quality profile.
func (s *Store) PlanTVUpgrade(ctx context.Context, series int64, season int, episodes []int64, c release.Candidate, at time.Time) ([]TVUpgradeDecision, error) {
	var out []TVUpgradeDecision
	err := s.tx(ctx, func(tx *sql.Tx) error {
		m, key, err := seriesRule(ctx, tx, series)
		if err != nil {
			return err
		}
		if key == "" {
			return fmt.Errorf("%w: series has no quality profile", ErrEpisodeIneligible)
		}
		p, err := loadProfile(ctx, tx, key)
		if err != nil {
			return err
		}
		for _, ep := range episodes {
			d, err := planTVUpgrade(ctx, tx, m, p, series, season, ep, 0, c, at)
			if err != nil {
				return err
			}
			out = append(out, d)
		}
		return nil
	})
	return out, err
}

// ReserveTVUpgrade claims episodes for a verified-better replacement. Every
// episode must have an active, recently available asset with verified
// quality below the profile cutoff. The active asset is not touched.
func (s *Store) ReserveTVUpgrade(ctx context.Context, series int64, season int, episodes []int64, c release.Candidate, at time.Time) (int64, error) {
	return s.reserveTVUpgrade(ctx, series, season, episodes, c, "", at)
}

// ReserveOperatorTVUpgrade only accepts a singleton episode whose previous
// file is not shared. Multi-episode repacking has different retirement
// semantics and is intentionally not automatic.
func (s *Store) ReserveOperatorTVUpgrade(ctx context.Context, series int64, season int, episode int64, c release.Candidate, ref string, at time.Time) (int64, error) {
	if !ValidReleaseReference(ref) {
		return 0, television.ErrInvalidManifest
	}
	return s.reserveTVUpgrade(ctx, series, season, []int64{episode}, c, ref, at)
}

// ReserveOperatorTVPackUpgrade claims only episodes whose complete current
// shared-file groups are all in the target set.
func (s *Store) ReserveOperatorTVPackUpgrade(ctx context.Context, series int64, season int, episodes []int64, c release.Candidate, ref string, at time.Time) (int64, error) {
	if len(episodes) < 2 || !c.TV.Pack || !ValidReleaseReference(ref) {
		return 0, television.ErrInvalidManifest
	}
	return s.reserveTVUpgrade(ctx, series, season, episodes, c, ref, at)
}

func (s *Store) reserveTVUpgrade(ctx context.Context, series int64, season int, episodes []int64, c release.Candidate, ref string, at time.Time) (int64, error) {
	if !television.ValidID(series) || season < 0 || season > 999 || len(episodes) == 0 || len(episodes) > 200 || len(c.Title) > 300 {
		return 0, television.ErrInvalidMetadata
	}
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		m, key, err := seriesRule(ctx, tx, series)
		if err != nil {
			return err
		}
		if key == "" {
			return fmt.Errorf("%w: series has no quality profile", ErrEpisodeIneligible)
		}
		p, err := loadProfile(ctx, tx, key)
		if err != nil {
			return err
		}
		if ref != "" {
			if err := releaseCooling(ctx, tx, ref, at); err != nil {
				return err
			}
			var busy bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM operator_tv_work w
				JOIN tv_batches b ON b.id=w.batch WHERE b.series=? AND b.season=? AND w.state IN ('pending','intervention'))`, series, season).Scan(&busy); err != nil {
				return err
			}
			if busy {
				return ErrBatchActive
			}
		}
		seen := map[int64]bool{}
		groups := map[string]int{}
		for _, ep := range episodes {
			if seen[ep] {
				return television.ErrInvalidMetadata
			}
			seen[ep] = true
			d, err := planTVUpgrade(ctx, tx, m, p, series, season, ep, 0, c, at)
			if err != nil {
				return err
			}
			if !d.Eligible {
				return fmt.Errorf("%w: episode %d %s", ErrEpisodeIneligible, ep, d.Reason)
			}
			if ref != "" {
				var asset string
				if err := tx.QueryRowContext(ctx, "SELECT asset_ref FROM tv_episode_active WHERE episode_id=?", ep).Scan(&asset); err != nil {
					return err
				}
				groups[asset]++
			}
		}
		for asset, targeted := range groups {
			var active int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM tv_episode_active WHERE asset_ref=?", asset).Scan(&active); err != nil {
				return err
			}
			if active != targeted {
				return ErrEpisodeIneligible
			}
		}
		r, err := tx.ExecContext(ctx, `INSERT INTO tv_batches(series,season,created_at,purpose,release_title,advertised_resolution,advertised_source)
			VALUES(?,?,?,'upgrade',?,?,?)`, series, season, at.UnixMilli(), c.Title, c.Quality.Value, c.Source.Value)
		if err != nil {
			return err
		}
		if id, err = r.LastInsertId(); err != nil {
			return err
		}
		for _, ep := range episodes {
			if _, err := tx.ExecContext(ctx, "INSERT INTO tv_batch_members(batch,episode_id,state) VALUES(?,?,'reserved')", id, ep); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO tv_episode_claims(episode_id,batch) VALUES(?,?)", ep, id); err != nil {
				return err
			}
			if err := tvHistory(ctx, tx, ep, id, "upgrade_reserved", "", c.Title); err != nil {
				return err
			}
		}
		if ref != "" {
			_, err := tx.ExecContext(ctx, "INSERT INTO operator_tv_work(batch,release_ref,due) VALUES(?,?,?)", id, ref, at.UnixMilli())
			return err
		}
		return nil
	})
	return id, err
}

// TVUpgradeTarget reconnects a verified replacement to its
// currently active predecessor. Before activation, a crash can replay the
// same swap; after activation the worker only completes catalog evidence.
func (s *Store) TVUpgradeTarget(ctx context.Context, batch int64, asset string) (previous, advertised, verified string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT a.asset_ref,b.advertised_resolution,f.verified_resolution
		FROM tv_batches b JOIN tv_files f ON f.batch=b.id JOIN tv_batch_members m ON m.batch=b.id
		JOIN tv_file_episodes x ON x.asset_ref=f.asset_ref AND x.episode_id=m.episode_id
		JOIN tv_episode_active a ON a.episode_id=m.episode_id
		WHERE b.id=? AND b.purpose='upgrade' AND f.asset_ref=? AND m.state='materialized' AND a.asset_ref<>f.asset_ref
		GROUP BY a.asset_ref,b.advertised_resolution,f.verified_resolution
		HAVING count(*)=(SELECT count(*) FROM tv_file_episodes g WHERE g.asset_ref=f.asset_ref)
		   AND count(*)=(SELECT count(*) FROM tv_episode_active a2 WHERE a2.asset_ref=a.asset_ref)`, batch, asset).Scan(&previous, &advertised, &verified)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrUpgradePartition
	}
	return
}

func (s *Store) TVBatchFileRefs(ctx context.Context, batch int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT asset_ref FROM tv_files WHERE batch=? ORDER BY asset_ref", batch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}

// ReleaseCooldowns reports, for each listed release reference that is still
// cooling down at now, when it becomes selectable again. References without a
// cooldown, or whose cooldown has expired, are absent from the result.
func (s *Store) ReleaseCooldowns(ctx context.Context, refs []string, now time.Time) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	for _, ref := range refs {
		if ref == "" {
			continue
		}
		var until int64
		err := s.db.QueryRowContext(ctx, "SELECT until FROM release_cooldowns WHERE release=?", ref).Scan(&until)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if until > now.UnixMilli() {
			out[ref] = time.UnixMilli(until).UTC()
		}
	}
	return out, nil
}

func releaseCooling(ctx context.Context, tx *sql.Tx, ref string, at time.Time) error {
	var until int64
	err := tx.QueryRowContext(ctx, "SELECT until FROM release_cooldowns WHERE release=?", ref).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if until > at.UnixMilli() {
		return ErrReleaseCooldown
	}
	return nil
}

func addReleaseCooldown(ctx context.Context, tx *sql.Tx, ref, reason string, until time.Time) error {
	if ref == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO release_cooldowns(release,until,reason) VALUES(?,?,?)
		ON CONFLICT(release) DO UPDATE SET until=max(until,excluded.until),reason=excluded.reason`, ref, until.UnixMilli(), reason)
	return err
}

// FailTVBatch closes a batch after a definitive failure (for example a
// replacement that failed verification). It frees unimported claims, marks
// unimported files failed, cools down the release and never touches active
// assets. Submissions still being written or reconciled cannot be failed.
func (s *Store) FailTVBatch(ctx context.Context, batch int64, reason string, cooldown time.Duration, at time.Time) error {
	return s.failTVBatch(ctx, batch, "", reason, cooldown, at)
}

// FailTVBatchUnsubmitted closes a batch whose release proved unusable before
// any submission (for example the indexer no longer has the item). It cools
// down that release so the episodes are not paired with it again. It refuses
// once any submission exists: after a write, only FailTVBatch applies.
func (s *Store) FailTVBatchUnsubmitted(ctx context.Context, batch int64, ref, reason string, cooldown time.Duration, at time.Time) error {
	if !ValidReleaseReference(ref) {
		return television.ErrInvalidMetadata
	}
	return s.failTVBatch(ctx, batch, ref, reason, cooldown, at)
}

func (s *Store) failTVBatch(ctx context.Context, batch int64, unsubmitted, reason string, cooldown time.Duration, at time.Time) error {
	if reason == "" || len(reason) > 200 {
		return television.ErrInvalidMetadata
	}
	if cooldown <= 0 {
		cooldown = DefaultReleaseCooldown
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		var closed string
		if err := tx.QueryRowContext(ctx, "SELECT closed FROM tv_batches WHERE id=?", batch).Scan(&closed); err != nil {
			return err
		}
		if closed != "" {
			return nil
		}
		x, err := scanTVSubmission(tx.QueryRowContext(ctx, "SELECT "+tvSubmissionFields+" FROM tv_submissions WHERE batch=?", batch))
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if unsubmitted != "" {
				var ref string
				if err := tx.QueryRowContext(ctx, "SELECT release_ref FROM operator_tv_work WHERE batch=?", batch).Scan(&ref); err != nil {
					return err
				}
				if ref != unsubmitted {
					return television.ErrIdentityConflict
				}
			}
			if err := addReleaseCooldown(ctx, tx, unsubmitted, reason, at.Add(cooldown)); err != nil {
				return err
			}
		case err != nil:
			return err
		case unsubmitted != "", x.State == Submitting || x.State == Uncertain:
			return ErrBatchActive
		default:
			if err := addReleaseCooldown(ctx, tx, x.Release, reason, at.Add(cooldown)); err != nil {
				return err
			}
		}
		members, err := readTVBatch(ctx, tx, batch)
		if err != nil {
			return err
		}
		for _, m := range members {
			if m.State == "imported" {
				continue
			}
			if _, err := tx.ExecContext(ctx, "UPDATE tv_batch_members SET state='failed_release' WHERE batch=? AND episode_id=?", batch, m.EpisodeID); err != nil {
				return err
			}
			if err := tvHistory(ctx, tx, m.EpisodeID, batch, "acquisition_failed", "", reason); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM tv_episode_claims WHERE batch=?", batch); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tv_files SET lifecycle='failed' WHERE batch=? AND lifecycle='materialized'`, batch); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tv_batches SET closed=? WHERE id=?", reason, batch); err != nil {
			return err
		}
		// Terminate eligible operator work in the same transaction. A crash
		// after releasing the claims must not leave a closed batch queued.
		_, err = tx.ExecContext(ctx, `UPDATE operator_tv_work SET state='failed', due=?, failure=?
			WHERE batch=? AND state='pending'`, at.UnixMilli(), reason, batch)
		return err
	})
}

type TVEpisodeAsset struct {
	AssetRef             string  `json:"asset_reference"`
	StorageID            string  `json:"storage_id"`
	Batch                int64   `json:"batch"`
	Purpose              string  `json:"purpose"`
	Lifecycle            string  `json:"lifecycle"`
	Active               bool    `json:"active"`
	ReleaseTitle         string  `json:"release_title,omitempty"`
	AdvertisedResolution string  `json:"advertised_resolution,omitempty"`
	AdvertisedSource     string  `json:"advertised_source,omitempty"`
	VerifiedResolution   string  `json:"verified_resolution,omitempty"`
	Episodes             []int64 `json:"covers_episodes"`
	ImportedAt           int64   `json:"imported_at,omitempty"`
	SupersededBy         string  `json:"superseded_by,omitempty"`
}

// EpisodeAssets returns every historical and active asset associated with
// an episode, newest first. Active marks the current association only.
func (s *Store) EpisodeAssets(ctx context.Context, episode int64) ([]TVEpisodeAsset, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT f.asset_ref,f.storage_id,f.batch,b.purpose,f.lifecycle,
		EXISTS(SELECT 1 FROM tv_episode_active a WHERE a.episode_id=? AND a.asset_ref=f.asset_ref),
		f.release_title,f.advertised_resolution,f.advertised_source,f.verified_resolution,coalesce(f.imported_at,0),f.superseded_by
		FROM tv_file_episodes fe JOIN tv_files f ON f.asset_ref=fe.asset_ref JOIN tv_batches b ON b.id=f.batch
		WHERE fe.episode_id=? ORDER BY f.batch DESC, f.asset_ref`, episode, episode)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TVEpisodeAsset
	for rows.Next() {
		var a TVEpisodeAsset
		if err := rows.Scan(&a.AssetRef, &a.StorageID, &a.Batch, &a.Purpose, &a.Lifecycle, &a.Active, &a.ReleaseTitle,
			&a.AdvertisedResolution, &a.AdvertisedSource, &a.VerifiedResolution, &a.ImportedAt, &a.SupersededBy); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		eps, err := s.db.QueryContext(ctx, "SELECT episode_id FROM tv_file_episodes WHERE asset_ref=? ORDER BY episode_id", out[i].AssetRef)
		if err != nil {
			return nil, err
		}
		for eps.Next() {
			var id int64
			if err := eps.Scan(&id); err != nil {
				eps.Close()
				return nil, err
			}
			out[i].Episodes = append(out[i].Episodes, id)
		}
		eps.Close()
	}
	return out, nil
}

type TVHistoryEvent struct {
	At     int64  `json:"at"`
	Kind   string `json:"kind"`
	Batch  int64  `json:"batch,omitempty"`
	Asset  string `json:"asset_reference,omitempty"`
	Detail string `json:"detail,omitempty"`
}

func (s *Store) EpisodeHistory(ctx context.Context, episode int64, limit int) ([]TVHistoryEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT at,kind,coalesce(batch,0),asset_ref,detail FROM tv_episode_history
		WHERE episode_id=? ORDER BY id DESC LIMIT ?`, episode, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TVHistoryEvent
	for rows.Next() {
		var e TVHistoryEvent
		if err := rows.Scan(&e.At, &e.Kind, &e.Batch, &e.Asset, &e.Detail); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
