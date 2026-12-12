package acquire

import (
	"context"
	"errors"
	"strings"
	"time"
)

type State string

const (
	Requested    State = "requested"
	Admitted     State = "admitted"
	Searching    State = "searching"
	Selected     State = "release_selected"
	Submitting   State = "submitting"
	Uncertain    State = "submission_uncertain"
	Accepted     State = "accepted"
	Acquiring    State = "acquiring"
	Ready        State = "backend_ready"
	Published    State = "published"
	Notified     State = "media_server_notified"
	Indexed      State = "indexed"
	Accessible   State = "accessible"
	Sampled      State = "sampled_playable"
	Failed       State = "failed"
	Canceled     State = "canceled"
	Intervention State = "requires_intervention"
)

var transitions = map[State][]State{
	Requested: {Admitted, Canceled}, Admitted: {Searching, Selected, Canceled}, Searching: {Selected, Failed, Intervention, Canceled}, Selected: {Submitting, Canceled},
	Submitting: {Uncertain, Accepted, Failed, Searching, Intervention},
	Uncertain:  {Accepted, Intervention},
	Accepted:   {Acquiring}, Acquiring: {Ready, Failed, Searching, Intervention},
	Ready: {Published, Failed, Intervention}, Published: {Notified, Intervention}, Notified: {Indexed, Intervention, Canceled},
	Indexed: {Accessible, Intervention, Canceled}, Accessible: {Sampled, Intervention, Canceled},
}

type Class string

const (
	Unknown         Class = "uncertain_write"
	Outage          Class = "provider_outage"
	Auth            Class = "authentication"
	RateLimit       Class = "rate_limit"
	Release         Class = "individual_release"
	Missing         Class = "no_correlated_receipt"
	EvidencePending Class = "evidence_pending"
	NoRelease       Class = "no_eligible_release"
	Budget          Class = "budget_exhausted"
	Contract        Class = "invalid_provider_evidence"
	// NotSent means the adapter failed before any backend mutation was
	// attempted (for example the NZB could not be fetched). It is the only
	// submission error that may be retried without reconciliation.
	NotSent Class = "not_submitted"
	// Superseded ends evidence collection for an asset that a verified
	// upgrade replaced. It records no availability or playback evidence.
	Superseded Class = "superseded_by_upgrade"
)

// Fault is sanitized adapter output. No arbitrary upstream response is persisted.
// Definitive is only meaningful for rejection of an individual release.
type Fault struct {
	Class      Class
	RetryAfter time.Duration
	Definitive bool
}

func (f *Fault) Error() string { return string(f.Class) }

func classify(err error) Fault {
	var f *Fault
	if errors.As(err, &f) {
		switch f.Class {
		case Outage, Auth, RateLimit, Release, Contract, Unknown, NotSent:
			return *f
		}
	}
	return Fault{Class: Outage}
}

type Intent struct {
	ID      int64  `json:"id"`
	Movie   string `json:"movie"`
	State   State  `json:"state"`
	Key     string `json:"submission_key,omitempty"`
	Release string `json:"release,omitempty"`
	Receipt string `json:"receipt,omitempty"`
	Asset   string `json:"asset,omitempty"`
	Failure Class  `json:"failure,omitempty"`
	Checks  int    `json:"stage_checks"`
	Due     int64  `json:"due_unix_ms"`
}

type Event struct {
	State  State `json:"state"`
	Reason Class `json:"reason,omitempty"`
	At     int64 `json:"at_unix_ms"`
}

type Submission struct{ Key, Release string }
type Receipt struct{ Key, ID string }
type Progress struct {
	Ready bool
	Asset string
}

type Backend interface {
	Submit(context.Context, Submission) (Receipt, error)
	// Find returns zero or more plausible receipts. Missing is never proof
	// a write did not happen; only one exact match can advance the intent.
	Find(context.Context, Submission) ([]Receipt, error)
	Status(context.Context, Receipt) (Progress, error)
}

// Searcher selects an eligible opaque release reference. Provider URLs and
// credentials must never be returned as a durable reference.
type Searcher interface {
	Select(context.Context, string) (string, error)
}

func ValidReleaseReference(ref string) bool {
	if len(ref) == 0 || len(ref) > 256 || strings.Contains(ref, "://") || strings.Contains(strings.ToLower(ref), "apikey") {
		return false
	}
	for _, c := range ref {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == ':', c == '/', c == '.', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// AlternativeSearcher must produce a stable, opaque reference for a release,
// never a signed URL. The worker independently rejects any excluded result.
type AlternativeSearcher interface {
	Searcher
	SelectAlternative(context.Context, string, []string) (string, error)
}

type EvidenceKind string

const (
	Catalog   EvidenceKind = "catalog_association"
	AssetRead EvidenceKind = "verified_asset_read"
	Decoded   EvidenceKind = "decoded_time_progress"
	HTTP      EvidenceKind = "http_success"
	Metadata  EvidenceKind = "metadata_probe"
)

type Evidence struct {
	Kind             EvidenceKind
	Asset            string
	Bytes, DecodedMS int
}

// Library side effects here are synthetic and repeatable. A live implementation
// needs its own durable claims/reconciliation before replacing these methods.
type Library interface {
	Publish(context.Context, string) error
	Notify(context.Context, string) error
	Supports(EvidenceKind) bool
	Observe(context.Context, string, EvidenceKind) (Evidence, error)
}

func supports(e Evidence, expected EvidenceKind, asset string) bool {
	if asset == "" || e.Asset != asset || e.Kind != expected {
		return false
	}
	switch expected {
	case Catalog:
		return true
	case AssetRead:
		return e.Bytes > 0
	case Decoded:
		return e.DecodedMS >= 1000
	}
	return false
}
