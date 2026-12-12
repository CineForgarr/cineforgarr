// Package simulation implements offline, synthetic adapters. It never uses
// the network, reads media bytes, or creates links.
package simulation

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
)

type Backend struct {
	db          *sql.DB
	afterAccept func() error
}

func Open(ctx context.Context, path string, afterAccept func() error) (*Backend, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS synthetic_receipts (
		key TEXT PRIMARY KEY, release TEXT NOT NULL, receipt TEXT NOT NULL UNIQUE
	); CREATE TABLE IF NOT EXISTS synthetic_catalog (path TEXT PRIMARY KEY)`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Backend{db, afterAccept}, nil
}

func (b *Backend) Close() error { return b.db.Close() }

// SyntheticRelease resolves a receipt inside the isolated fixture provider.
func (b *Backend) SyntheticRelease(ctx context.Context, receipt string) (string, error) {
	var ref string
	err := b.db.QueryRowContext(ctx, "SELECT release FROM synthetic_receipts WHERE receipt=?", receipt).Scan(&ref)
	return ref, err
}

func (b *Backend) SyntheticReceiptPage(ctx context.Context, limit, offset int) ([]acquire.Receipt, int, error) {
	var total int
	if err := b.db.QueryRowContext(ctx, "SELECT count(*) FROM synthetic_receipts").Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := b.db.QueryContext(ctx, "SELECT key,receipt FROM synthetic_receipts ORDER BY rowid DESC LIMIT ? OFFSET ?", limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []acquire.Receipt{}
	for rows.Next() {
		var r acquire.Receipt
		if err := rows.Scan(&r.Key, &r.ID); err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

func (b *Backend) RecordSyntheticCatalog(ctx context.Context, path string) error {
	_, err := b.db.ExecContext(ctx, "INSERT INTO synthetic_catalog(path) VALUES(?) ON CONFLICT DO NOTHING", path)
	return err
}

func (b *Backend) SyntheticCatalog(ctx context.Context, path string) (bool, error) {
	var found bool
	err := b.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM synthetic_catalog WHERE path=?)", path).Scan(&found)
	return found, err
}

func (b *Backend) Submit(ctx context.Context, s acquire.Submission) (acquire.Receipt, error) {
	r := acquire.Receipt{Key: s.Key, ID: "mock-" + s.Key}
	if _, err := b.db.ExecContext(ctx, "INSERT INTO synthetic_receipts VALUES(?,?,?)", s.Key, s.Release, r.ID); err != nil {
		return acquire.Receipt{}, &acquire.Fault{Class: acquire.Unknown}
	}
	if b.afterAccept != nil {
		if err := b.afterAccept(); err != nil {
			return acquire.Receipt{}, err
		}
	}
	return r, nil
}

func (b *Backend) Find(ctx context.Context, s acquire.Submission) ([]acquire.Receipt, error) {
	var receipt string
	err := b.db.QueryRowContext(ctx, "SELECT receipt FROM synthetic_receipts WHERE key=? AND release=?", s.Key, s.Release).Scan(&receipt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []acquire.Receipt{{Key: s.Key, ID: receipt}}, nil
}

func (b *Backend) Status(ctx context.Context, r acquire.Receipt) (acquire.Progress, error) {
	var id string
	err := b.db.QueryRowContext(ctx, "SELECT receipt FROM synthetic_receipts WHERE key=? AND receipt=?", r.Key, r.ID).Scan(&id)
	if err != nil {
		return acquire.Progress{}, err
	}
	return acquire.Progress{Ready: true, Asset: "synthetic-asset:" + id}, nil
}

type Library struct{}

func (Library) Publish(context.Context, string) error { return nil }
func (Library) Notify(context.Context, string) error  { return nil }
func (Library) Supports(k acquire.EvidenceKind) bool  { return k == acquire.Catalog }
func (Library) Observe(_ context.Context, asset string, kind acquire.EvidenceKind) (acquire.Evidence, error) {
	if kind != acquire.Catalog {
		return acquire.Evidence{}, nil
	}
	return acquire.Evidence{Kind: kind, Asset: asset}, nil
}
