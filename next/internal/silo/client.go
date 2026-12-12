// Package silo defines the capability and evidence boundary used by the local
// fixture adapter. It does not contact or implement a production Silo server.
package silo

import (
	"context"
	"errors"
	"fmt"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
)

type Capabilities struct {
	Autoscan         bool
	Catalog          bool
	Accessible       bool
	PlaybackProgress bool
}

type File struct {
	ID    string
	Path  string
	Asset string
}

type Client interface {
	Capabilities(context.Context) (Capabilities, error)
	Notify(context.Context, string) error
	Find(context.Context, string) ([]File, error)
	Observe(context.Context, string, acquire.EvidenceKind) (acquire.Evidence, error)
}

var ErrUnavailable = errors.New("synthetic media server unavailable")

// Fixture is an offline, deterministic Silo-shaped adapter for local tests.
// It deliberately emits no playback evidence unless explicitly configured.
type Fixture struct {
	Caps                   Capabilities
	Files                  []File
	Observations           map[string]acquire.Evidence
	NotifyCalls            int
	FindCalls              int
	ObserveCalls           int
	LoseNextNotifyResponse bool
	Fail                   error
	// UniqueIDs gives every notified path its own file ID instead of the
	// single legacy "fixture-file-1".
	UniqueIDs bool
}

func (f *Fixture) Capabilities(context.Context) (Capabilities, error) {
	if f.Fail != nil {
		return Capabilities{}, ErrUnavailable
	}
	return f.Caps, nil
}
func (f *Fixture) Notify(_ context.Context, path string) error {
	f.NotifyCalls++
	if f.Fail != nil {
		return ErrUnavailable
	}
	if !f.Caps.Autoscan {
		return errors.New("autoscan unsupported")
	}
	id := "fixture-file-1"
	if f.UniqueIDs {
		id = fmt.Sprintf("fixture-file-%d", len(f.Files)+1)
	}
	f.Files = append(f.Files, File{ID: id, Path: path})
	if f.LoseNextNotifyResponse {
		f.LoseNextNotifyResponse = false
		return errors.New("fixture response lost after acceptance")
	}
	return nil
}
func (f *Fixture) Find(_ context.Context, path string) ([]File, error) {
	f.FindCalls++
	if f.Fail != nil {
		return nil, ErrUnavailable
	}
	var out []File
	for _, row := range f.Files {
		if row.Path == path {
			out = append(out, row)
		}
	}
	return out, nil
}
func (f *Fixture) Observe(_ context.Context, id string, k acquire.EvidenceKind) (acquire.Evidence, error) {
	f.ObserveCalls++
	if f.Fail != nil {
		return acquire.Evidence{}, ErrUnavailable
	}
	return f.Observations[id+"|"+string(k)], nil
}
