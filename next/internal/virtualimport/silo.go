package virtualimport

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"sync"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/silo"
)

// Coordinator implements the app's library boundary using owned publication
// records plus a capability-gated Silo protocol client.
type Coordinator struct {
	Manager *Manager
	Server  silo.Client
	// Verifier confirms replacement assets before any active switch. Without
	// it, replacements are refused.
	Verifier StorageVerifier
	// ReadSample, when positive, makes the coordinator produce accessibility
	// evidence itself: it reads up to ReadSample bytes at the start and the
	// middle of the published link (through the real mount). It never reads
	// a whole file. Zero leaves accessibility to the media server.
	ReadSample int64
	// CapabilityTTL, when positive, reuses the last capability documents
	// for this long. Each notify and observation otherwise reads them again,
	// which multiplies media-server requests on a large season pack and runs
	// into its rate limit. Zero reads them every time.
	CapabilityTTL time.Duration
	mu            sync.RWMutex
	caps          silo.Capabilities
	capsAt        time.Time
}

// serverFault classifies a media-server error. A rate limit keeps its
// Retry-After so callers wait instead of treating it as an outage.
func serverFault(err error) error {
	var f *silo.Fault
	if errors.As(err, &f) && f.Status == 429 {
		return &acquire.Fault{Class: acquire.RateLimit, RetryAfter: f.RetryAfter}
	}
	return &acquire.Fault{Class: acquire.Outage}
}

// importFault classifies an import error. The original error stays in the
// chain (errors.Is) so callers can report which check failed.
func importFault(err error) error {
	switch {
	case errors.Is(err, ErrMountUnavailable), errors.Is(err, ErrLibraryUnavailable):
		return errors.Join(&acquire.Fault{Class: acquire.Outage}, err)
	case errors.Is(err, ErrAssetUnavailable), errors.Is(err, ErrUnsafePath), errors.Is(err, ErrIdentity), errors.Is(err, ErrCollision), errors.Is(err, ErrIntervention):
		return errors.Join(&acquire.Fault{Class: acquire.Contract}, err)
	default:
		return errors.Join(&acquire.Fault{Class: acquire.Outage}, err)
	}
}

func NewCoordinator(m *Manager, s silo.Client) (*Coordinator, error) {
	if m == nil || s == nil {
		return nil, errors.New("virtual import manager and media server are required")
	}
	return &Coordinator{Manager: m, Server: s}, nil
}

func (c *Coordinator) capabilities(ctx context.Context) (silo.Capabilities, error) {
	if c.CapabilityTTL > 0 {
		c.mu.RLock()
		caps, at := c.caps, c.capsAt
		c.mu.RUnlock()
		if !at.IsZero() && time.Since(at) < c.CapabilityTTL {
			return caps, nil
		}
	}
	caps, err := c.Server.Capabilities(ctx)
	if err != nil {
		return silo.Capabilities{}, serverFault(err)
	}
	c.mu.Lock()
	c.caps, c.capsAt = caps, time.Now()
	c.mu.Unlock()
	return caps, nil
}

// CatalogConfirmed reports whether the media server already associated this
// exact asset generation with a file (a durable, confirmed notification).
func (c *Coordinator) CatalogConfirmed(ctx context.Context, asset string) (bool, error) {
	id, generation, err := splitAssetReference(asset)
	if err != nil {
		return false, nil
	}
	var ok bool
	err = c.Manager.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM notifications WHERE asset_id=? AND generation=? AND state='confirmed' AND file_id<>'')", id, generation).Scan(&ok)
	return ok, err
}

func (c *Coordinator) Publish(ctx context.Context, asset string) error {
	_, err := c.Manager.Publish(ctx, asset)
	if errors.Is(err, ErrMountUnavailable) || errors.Is(err, ErrLibraryUnavailable) {
		return errors.Join(&acquire.Fault{Class: acquire.Outage}, err)
	}
	if errors.Is(err, ErrAssetUnavailable) || errors.Is(err, ErrUnsafePath) || errors.Is(err, ErrIdentity) || errors.Is(err, ErrCollision) || errors.Is(err, ErrIntervention) {
		return errors.Join(&acquire.Fault{Class: acquire.Contract}, err)
	}
	return err
}

func (c *Coordinator) Notify(ctx context.Context, asset string) error {
	id, generation, err := splitAssetReference(asset)
	if err != nil {
		return &acquire.Fault{Class: acquire.Contract}
	}
	path, err := c.Manager.Path(ctx, asset)
	if err != nil {
		return importFault(err)
	}
	caps, err := c.capabilities(ctx)
	if err != nil {
		return err
	}
	var state, fileID string
	err = c.Manager.db.QueryRowContext(ctx, "SELECT state,file_id FROM notifications WHERE asset_id=? AND generation=?", id, generation).Scan(&state, &fileID)
	if err == nil {
		switch state {
		case "delivered", "confirmed":
			return nil
		case "sending", "uncertain":
			rows, e := c.Server.Find(ctx, path)
			if e != nil {
				return serverFault(e)
			}
			if len(rows) != 1 || rows[0].ID == "" || rows[0].Path != path {
				_, _ = c.Manager.db.ExecContext(ctx, "UPDATE notifications SET state='intervention' WHERE asset_id=? AND generation=?", id, generation)
				return &acquire.Fault{Class: acquire.Contract}
			}
			if e = c.confirm(ctx, id, generation, rows[0].ID); e != nil {
				return e
			}
			return nil
		default:
			return &acquire.Fault{Class: acquire.Contract}
		}
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !caps.Autoscan {
		return &acquire.Fault{Class: acquire.Contract}
	}
	if _, err = c.Manager.db.ExecContext(ctx, "INSERT INTO notifications(asset_id,generation,state) VALUES(?,?,'sending')", id, generation); err != nil {
		return err
	}
	if err = c.Server.Notify(ctx, path); err != nil {
		_, persistErr := c.Manager.db.ExecContext(ctx, "UPDATE notifications SET state='uncertain' WHERE asset_id=? AND generation=?", id, generation)
		if persistErr != nil {
			return persistErr
		}
		return &acquire.Fault{Class: acquire.Unknown}
	}
	_, err = c.Manager.db.ExecContext(ctx, "UPDATE notifications SET state='delivered' WHERE asset_id=? AND generation=?", id, generation)
	return err
}

func (c *Coordinator) confirm(ctx context.Context, id string, generation int, fileID string) error {
	tx, err := c.Manager.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "UPDATE notifications SET state='confirmed',file_id=? WHERE asset_id=? AND generation=?", fileID, id, generation); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE publications SET media_file_id=? WHERE asset_id=? AND generation=?", fileID, id, generation); err != nil {
		return err
	}
	return tx.Commit()
}

func (c *Coordinator) Supports(k acquire.EvidenceKind) bool {
	c.mu.RLock()
	caps := c.caps
	c.mu.RUnlock()
	switch k {
	case acquire.Catalog:
		return caps.Catalog
	case acquire.AssetRead:
		return caps.Accessible || c.ReadSample > 0
	case acquire.Decoded:
		return caps.PlaybackProgress
	}
	return false
}

func (c *Coordinator) Observe(ctx context.Context, asset string, k acquire.EvidenceKind) (acquire.Evidence, error) {
	id, generation, err := splitAssetReference(asset)
	if err != nil {
		return acquire.Evidence{}, &acquire.Fault{Class: acquire.Contract}
	}
	path, err := c.Manager.Path(ctx, asset)
	if err != nil {
		return acquire.Evidence{}, importFault(err)
	}
	if k == acquire.Catalog {
		caps, capErr := c.capabilities(ctx)
		if capErr != nil {
			return acquire.Evidence{}, capErr
		}
		if !caps.Catalog {
			return acquire.Evidence{}, nil
		}
		rows, e := c.Server.Find(ctx, path)
		if e != nil {
			return acquire.Evidence{}, serverFault(e)
		}
		if len(rows) != 1 || rows[0].ID == "" || rows[0].Path != path {
			return acquire.Evidence{}, nil
		}
		if e = c.confirm(ctx, id, generation, rows[0].ID); e != nil {
			return acquire.Evidence{}, e
		}
		evidence := acquire.Evidence{Kind: k, Asset: asset}
		if e = c.recordEvidence(ctx, id, generation, evidence); e != nil {
			return acquire.Evidence{}, e
		}
		return evidence, nil
	}
	if !c.Supports(k) {
		return acquire.Evidence{}, nil
	}
	var fileID string
	if err = c.Manager.db.QueryRowContext(ctx, "SELECT media_file_id FROM publications WHERE asset_id=? AND generation=?", id, generation).Scan(&fileID); err != nil || fileID == "" {
		return acquire.Evidence{}, nil
	}
	if k == acquire.AssetRead && c.ReadSample > 0 {
		return c.readSample(ctx, asset, id, generation, path)
	}
	evidence, e := c.Server.Observe(ctx, fileID, k)
	if e != nil {
		return acquire.Evidence{}, serverFault(e)
	}
	// A server that knows only its own file IDs reports evidence for the
	// exact file this publication confirmed; bind it to that asset here.
	if evidence.Kind == k && evidence.Asset == "" {
		evidence.Asset = asset
	}
	valid := evidence.Kind == k && evidence.Asset == asset
	if k == acquire.AssetRead {
		valid = valid && evidence.Bytes > 0
	}
	if k == acquire.Decoded {
		valid = valid && evidence.DecodedMS >= 1000
	}
	if valid {
		if err = c.recordEvidence(ctx, id, generation, evidence); err != nil {
			return acquire.Evidence{}, err
		}
	}
	return evidence, nil
}

// readSample opens the published library link (following it to the mounted
// source), confirms it is still the recorded source file and reads two bounded
// samples. Short or failed reads are not accessibility evidence.
func (c *Coordinator) readSample(ctx context.Context, asset, id string, generation int, path string) (acquire.Evidence, error) {
	if err := ctx.Err(); err != nil {
		return acquire.Evidence{}, err
	}
	var sourcePath string
	if err := c.Manager.db.QueryRowContext(ctx, "SELECT source_path FROM publications WHERE asset_id=? AND generation=?", id, generation).Scan(&sourcePath); err != nil {
		return acquire.Evidence{}, importFault(err)
	}
	if target, err := os.Readlink(path); err != nil || target != sourcePath {
		return acquire.Evidence{}, &acquire.Fault{Class: acquire.Contract}
	}
	f, err := os.Open(path)
	if err != nil {
		return acquire.Evidence{}, &acquire.Fault{Class: acquire.Outage}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return acquire.Evidence{}, &acquire.Fault{Class: acquire.Outage}
	}
	n := min(c.ReadSample, info.Size())
	buf := make([]byte, n)
	read := 0
	for _, off := range []int64{0, max(0, info.Size()/2-n/2)} {
		got, err := f.ReadAt(buf, off)
		if int64(got) != n && !(errors.Is(err, io.EOF) && off+int64(got) == info.Size()) {
			return acquire.Evidence{}, &acquire.Fault{Class: acquire.Outage}
		}
		read += got
	}
	evidence := acquire.Evidence{Kind: acquire.AssetRead, Asset: asset, Bytes: read}
	if err := c.recordEvidence(ctx, id, generation, evidence); err != nil {
		return acquire.Evidence{}, err
	}
	return evidence, nil
}

func (c *Coordinator) recordEvidence(ctx context.Context, id string, generation int, e acquire.Evidence) error {
	_, err := c.Manager.db.ExecContext(ctx, "INSERT INTO observations(asset_id,generation,kind,evidence_asset,bytes,decoded_ms,observed_at) VALUES(?,?,?,?,?,?,?)", id, generation, e.Kind, e.Asset, e.Bytes, e.DecodedMS, time.Now().UTC().UnixMilli())
	return err
}

var _ acquire.Library = (*Coordinator)(nil)

// Replace verifies the new asset with the backend, then switches the active
// library link atomically (same path) or publishes side by side and retires
// the old link. A definitive negative verification is reported as
// acquire.ErrReplacementRejected and leaves the original untouched.
func (c *Coordinator) Replace(ctx context.Context, oldAsset, newAsset string) error {
	if c.Verifier == nil {
		return &acquire.Fault{Class: acquire.Contract}
	}
	if err := c.Manager.ReplacementVerified(ctx, newAsset); err != nil {
		if err := c.Manager.VerifyCandidate(ctx, newAsset, c.Verifier); err != nil {
			if errors.Is(err, ErrVerificationFailed) {
				return errors.Join(acquire.ErrReplacementRejected, err)
			}
			return importFault(err)
		}
	}
	_, err := c.Manager.Replace(ctx, oldAsset, newAsset)
	if errors.Is(err, ErrPathMismatch) {
		if _, err := c.Manager.Publish(ctx, newAsset); err != nil {
			return importFault(err)
		}
		if err := c.Manager.Retire(ctx, oldAsset); err != nil {
			return importFault(err)
		}
		return nil
	}
	if err != nil {
		return importFault(err)
	}
	return nil
}

// CheckAsset adapts the manager's classification to the acquisition probe.
func (c *Coordinator) CheckAsset(ctx context.Context, asset, storageID string) (acquire.AssetCheck, error) {
	got, err := c.Manager.CheckAsset(ctx, asset, storageID)
	return acquire.AssetCheck(got), err
}
