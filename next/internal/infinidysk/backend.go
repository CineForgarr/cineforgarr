package infinidysk

import (
	"context"
	"errors"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
)

// NZBResolver must map an opaque persisted release reference to bounded NZB
// bytes without returning credentials in errors. Persisted references must not
// contain bearer/API tokens. A credential vault is outside this checkpoint.
type NZBResolver interface {
	ResolveNZB(context.Context, string) ([]byte, error)
}

// ProgressReader is deliberately separate from addfile/queue acceptance. It
// must correlate the exact backend receipt to its resulting asset before
// returning Ready. Transport success, queue presence and filename alone are
// not materialization evidence.
type ProgressReader interface {
	ReadProgress(context.Context, Receipt) (acquire.Progress, error)
}

type Backend struct {
	SAB      *Client
	NZB      NZBResolver
	Progress ProgressReader
}

func NewBackend(sab *Client, nzb NZBResolver, progress ProgressReader) (*Backend, error) {
	if sab == nil || nzb == nil || progress == nil {
		return nil, errors.New("SAB client, NZB resolver and evidence reader are required")
	}
	return &Backend{SAB: sab, NZB: nzb, Progress: progress}, nil
}

var _ acquire.Backend = (*Backend)(nil)

func (b *Backend) Submit(ctx context.Context, s acquire.Submission) (acquire.Receipt, error) {
	data, err := b.NZB.ResolveNZB(ctx, s.Release)
	if err != nil {
		// No request was sent to InfiniDysk yet.
		return acquire.Receipt{}, &acquire.Fault{Class: acquire.NotSent}
	}
	r, err := b.SAB.AddFile(ctx, s.Key, data)
	if err != nil {
		return acquire.Receipt{}, mapFault(err)
	}
	return acquire.Receipt{Key: s.Key, ID: r.ID}, nil
}
func (b *Backend) Find(ctx context.Context, s acquire.Submission) ([]acquire.Receipt, error) {
	rs, err := b.SAB.Find(ctx, s.Key)
	if err != nil {
		return nil, mapFault(err)
	}
	out := make([]acquire.Receipt, 0, len(rs))
	for _, r := range rs {
		out = append(out, acquire.Receipt{Key: s.Key, ID: r.ID})
	}
	return out, nil
}
func (b *Backend) Status(ctx context.Context, r acquire.Receipt) (acquire.Progress, error) {
	p, err := b.Progress.ReadProgress(ctx, Receipt{ID: r.ID})
	if err != nil {
		return acquire.Progress{}, mapFault(err)
	}
	if p.Ready && p.Asset == "" {
		return acquire.Progress{}, &acquire.Fault{Class: acquire.Contract}
	}
	return p, nil
}
func mapFault(err error) error {
	var f *Fault
	if !errors.As(err, &f) {
		return &acquire.Fault{Class: acquire.Outage}
	}
	switch f.Kind {
	case Auth:
		return &acquire.Fault{Class: acquire.Auth}
	case RateLimit:
		return &acquire.Fault{Class: acquire.RateLimit, RetryAfter: f.RetryAfter}
	case Outage:
		return &acquire.Fault{Class: acquire.Outage}
	case UncertainWrite:
		return &acquire.Fault{Class: acquire.Unknown}
	case Rejected:
		return &acquire.Fault{Class: acquire.Release, Definitive: true}
	default:
		return &acquire.Fault{Class: acquire.Contract}
	}
}
