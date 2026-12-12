package infinidysk

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
)

// Traditional uses only shared SAB-compatible wire operations. It does
// not use InfiniDysk manifest, mount, verify or repair operations.
type Traditional struct {
	client       *Client
	category     string
	providerRoot string
}

type TraditionalState string

const (
	TraditionalUnknown  TraditionalState = "unknown"
	TraditionalQueued   TraditionalState = "queued"
	TraditionalFailed   TraditionalState = "failed"
	TraditionalComplete TraditionalState = "complete"
)

var categoryKey = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
var ErrReceiptAmbiguous = errors.New("traditional acquisition returned conflicting receipts")

func NewTraditional(client *Client, category, providerCompletedRoot string) (*Traditional, error) {
	if client == nil || !categoryKey.MatchString(category) || !filepath.IsAbs(providerCompletedRoot) ||
		filepath.Clean(providerCompletedRoot) != providerCompletedRoot || providerCompletedRoot == "/" {
		return nil, &Fault{Kind: Contract}
	}
	return &Traditional{client: client, category: category, providerRoot: providerCompletedRoot}, nil
}

func (s *Traditional) Submit(ctx context.Context, key string, nzb []byte) (Receipt, error) {
	return s.client.addFile(ctx, key, s.category, nzb)
}

func (s *Traditional) Reconcile(ctx context.Context, key string) ([]Receipt, error) {
	return s.client.Find(ctx, key)
}

// Observe takes an already correlated receipt. A bounded history response
// is release eligibility evidence, not file integrity. The resulting path
// is relative to the configured provider namespace and must still be
// mapped to a private local root and independently verified before import.
// Never serialize the provider's raw storage value in a public response.
func (s *Traditional) Observe(ctx context.Context, receipt Receipt) (TraditionalState, string, error) {
	stem := strings.TrimSuffix(receipt.Filename, ".nzb")
	if receipt.ID == "" || stem == "" || len(stem) > 96 || strings.ContainsAny(stem, "/\\?&") {
		return TraditionalUnknown, "", &Fault{Kind: Contract}
	}
	queue, err := s.client.page(ctx, "queue", stem)
	if err != nil {
		return TraditionalUnknown, "", err
	}
	history, err := s.client.page(ctx, "history", stem)
	if err != nil {
		return TraditionalUnknown, "", err
	}
	var state TraditionalState = TraditionalUnknown
	var relative string
	for _, row := range queue {
		if row.ID != receipt.ID {
			continue
		}
		if state != TraditionalUnknown || (row.Filename != stem && row.Filename != receipt.Filename) {
			return TraditionalUnknown, "", ErrReceiptAmbiguous
		}
		state = TraditionalQueued
	}
	for _, row := range history {
		if row.ID != receipt.ID {
			continue
		}
		if state != TraditionalUnknown || row.Category != s.category ||
			(row.NZBName != receipt.Filename && !(row.NZBName == "" && row.Filename == receipt.Filename)) {
			return TraditionalUnknown, "", ErrReceiptAmbiguous
		}
		switch strings.ToLower(row.Status) {
		case "failed":
			state = TraditionalFailed
		case "completed":
			if !filepath.IsAbs(row.Storage) || filepath.Clean(row.Storage) != row.Storage || strings.ContainsAny(row.Storage, "\\\r\n\x00") {
				return TraditionalUnknown, "", &Fault{Kind: Contract}
			}
			relative, err = filepath.Rel(s.providerRoot, row.Storage)
			if err != nil || relative == "." || !filepath.IsLocal(relative) {
				return TraditionalUnknown, "", &Fault{Kind: Contract}
			}
			state = TraditionalComplete
		default:
			return TraditionalUnknown, "", nil
		}
	}
	return state, relative, nil
}
