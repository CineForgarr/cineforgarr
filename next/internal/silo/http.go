package silo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
)

// Contract pins the upstream source this adapter was written against. It is
// static evidence, not proof that a deployed server matches.
const Contract = "Silo-Server/silo-server contracts/api/v2/openapi.json @ 4a74788ae9765785ec15365ca214fc31fc760020"

// LibraryMap binds one Cineforgarr library root to the Silo library that scans
// it and to the path Silo stores for that root (they differ across containers).
type LibraryMap struct {
	LocalRoot string `json:"local_root"`
	SiloRoot  string `json:"silo_root"`
	LibraryID string `json:"library_id"`
}

type HTTPOptions struct {
	Client    *http.Client
	Libraries []LibraryMap
	// CatalogWindow bounds Find to items Silo first saw recently. It keeps a
	// lookup to a few pages on a large catalog. Default 72h.
	CatalogWindow time.Duration
	// PlaybackWindow bounds playback-history reads. Default 14 days.
	PlaybackWindow time.Duration
	// MaxPages bounds every listing (200 rows per page). Default 10.
	MaxPages int
	// MaxResponseBytes bounds each response body. Default 4 MiB.
	MaxResponseBytes int64
	Now              func() time.Time
}

// HTTP is the live Silo v2 adapter. It uses only these operations:
// getScanCapabilities, startLibraryScan, getAdminCatalogCapabilities,
// listAdminCatalogItems, getAdminPlaybackHistoryCapabilities and
// listAdminPlaybackHistory. It never stores user names, client addresses or
// session identifiers; only file identity and measured watch seconds.
type HTTP struct {
	base     *url.URL
	key      string
	http     *http.Client
	libs     []LibraryMap
	window   time.Duration
	playback time.Duration
	pages    int
	max      int64
	now      func() time.Time
}

func cleanRoot(p string) (string, bool) {
	if p == "" || !path.IsAbs(p) {
		return "", false
	}
	return path.Clean(p), true
}

func NewHTTP(endpoint, apiKey string, o HTTPOptions) (*HTTP, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("invalid Silo endpoint")
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, errors.New("Silo API key is required")
	}
	if o.Client == nil {
		return nil, errors.New("an egress-bound HTTP client is required")
	}
	if len(o.Libraries) == 0 {
		return nil, errors.New("at least one Silo library mapping is required")
	}
	for i, l := range o.Libraries {
		local, ok1 := cleanRoot(l.LocalRoot)
		remote, ok2 := cleanRoot(l.SiloRoot)
		if !ok1 || !ok2 || strings.TrimSpace(l.LibraryID) == "" {
			return nil, errors.New("Silo library mappings need absolute roots and a library ID")
		}
		o.Libraries[i] = LibraryMap{LocalRoot: local, SiloRoot: remote, LibraryID: l.LibraryID}
	}
	if o.CatalogWindow <= 0 {
		o.CatalogWindow = 72 * time.Hour
	}
	if o.PlaybackWindow <= 0 {
		o.PlaybackWindow = 14 * 24 * time.Hour
	}
	if o.MaxPages <= 0 {
		o.MaxPages = 10
	}
	if o.MaxPages > 50 {
		return nil, errors.New("Silo page limit exceeds 50")
	}
	if o.MaxResponseBytes <= 0 {
		o.MaxResponseBytes = 4 << 20
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	base := *u
	base.Path = strings.TrimSuffix(base.Path, "/")
	return &HTTP{base: &base, key: apiKey, http: o.Client, libs: o.Libraries, window: o.CatalogWindow,
		playback: o.PlaybackWindow, pages: o.MaxPages, max: o.MaxResponseBytes, now: o.Now}, nil
}

func (h *HTTP) String() string   { return "Silo v2 client (credentials redacted)" }
func (h *HTTP) GoString() string { return h.String() }

// Fault classifies Silo responses without retaining bodies, which can contain
// private household data.
type Fault struct {
	Status     int
	RetryAfter time.Duration
}

func (f *Fault) Error() string { return fmt.Sprintf("Silo request failed (HTTP %d)", f.Status) }

// Map translates a local library path into the Silo library and stored path.
func (h *HTTP) Map(local string) (LibraryMap, string, bool) {
	if !path.IsAbs(local) || path.Clean(local) != local {
		return LibraryMap{}, "", false
	}
	for _, l := range h.libs {
		if rel, ok := strings.CutPrefix(local, l.LocalRoot+"/"); ok && rel != "" {
			return l, path.Join(l.SiloRoot, rel), true
		}
	}
	return LibraryMap{}, "", false
}

func (h *HTTP) do(ctx context.Context, method, p string, q url.Values, body any, dst any) error {
	u := *h.base
	u.Path += p
	u.RawQuery = q.Encode()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+h.key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := h.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		f := &Fault{Status: resp.StatusCode}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
			if n, e := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); e == nil && n >= 0 {
				f.RetryAfter = min(time.Duration(n)*time.Second, time.Hour)
			}
		}
		return f
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, h.max+1))
	if err != nil {
		return ErrUnavailable
	}
	if int64(len(data)) > h.max {
		return errors.New("Silo response exceeds the configured limit")
	}
	if dst == nil {
		return nil
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return errors.New("Silo response does not match the pinned contract")
	}
	return nil
}

type capability struct {
	State   string `json:"state"`
	Allowed *bool  `json:"allowed"`
}

func (c capability) usable() bool { return c.State == "available" && c.Allowed != nil && *c.Allowed }

// Capabilities reads three capability documents. Accessible is always false:
// Silo exposes no verified byte-read evidence; Cineforgarr reads the library
// link itself for that stage.
func (h *HTTP) Capabilities(ctx context.Context) (Capabilities, error) {
	var scan capability
	if err := h.do(ctx, http.MethodGet, "/api/v2/scan/capabilities", nil, nil, &scan); err != nil {
		return Capabilities{}, err
	}
	var catalog struct {
		capability
		Listing   *bool `json:"item_listing"`
		FilePaths *bool `json:"item_file_paths"`
	}
	if err := h.do(ctx, http.MethodGet, "/api/v2/admin/catalog/capabilities", nil, nil, &catalog); err != nil {
		return Capabilities{}, err
	}
	var history struct {
		capability
		Available *bool `json:"available"`
		Watch     *bool `json:"watch_measurement"`
	}
	if err := h.do(ctx, http.MethodGet, "/api/v2/admin/playback-history/capabilities", nil, nil, &history); err != nil {
		var f *Fault
		// A key without playback scopes still supports scan and catalog.
		if !errors.As(err, &f) || (f.Status != http.StatusForbidden && f.Status != http.StatusNotFound) {
			return Capabilities{}, err
		}
	}
	yes := func(b *bool) bool { return b != nil && *b }
	return Capabilities{
		Autoscan:         scan.usable(),
		Catalog:          catalog.usable() && yes(catalog.Listing) && yes(catalog.FilePaths),
		PlaybackProgress: history.usable() && yes(history.Available) && yes(history.Watch),
	}, nil
}

// Notify asks Silo to scan exactly the published file. startLibraryScan is
// marked non_retryable upstream; the coordinator records an uncertain notify
// and confirms through the catalog instead of re-sending.
func (h *HTTP) Notify(ctx context.Context, local string) error {
	lib, remote, ok := h.Map(local)
	if !ok {
		return errors.New("published path is outside every mapped Silo library")
	}
	var out struct {
		Status    string `json:"status"`
		Mode      string `json:"mode"`
		LibraryID string `json:"library_id"`
	}
	if err := h.do(ctx, http.MethodPost, "/api/v2/scan", nil, map[string]string{"library_id": lib.LibraryID, "path": remote}, &out); err != nil {
		return err
	}
	if out.Status != "accepted" || out.LibraryID != lib.LibraryID || (out.Mode != "file" && out.Mode != "subtree") {
		return errors.New("Silo did not accept a file scan for the mapped library")
	}
	return nil
}

type page struct {
	HasMore    bool   `json:"has_more"`
	NextCursor string `json:"next_cursor"`
}

// Find lists recently added catalog items in the mapped library and returns
// every version whose stored path is exactly the published path. A listing
// that does not finish within MaxPages is an error, never "not found".
func (h *HTTP) Find(ctx context.Context, local string) ([]File, error) {
	lib, remote, ok := h.Map(local)
	if !ok {
		return nil, errors.New("published path is outside every mapped Silo library")
	}
	q := url.Values{"library_id": {lib.LibraryID}, "include_file_paths": {"true"}, "limit": {"200"},
		"added_after": {h.now().Add(-h.window).UTC().Format(time.RFC3339)}}
	var out []File
	seen := map[string]bool{}
	for i := 0; i < h.pages; i++ {
		var body struct {
			Items *[]struct {
				ContentID string `json:"content_id"`
				Versions  []struct {
					FileID    string `json:"file_id"`
					FilePath  string `json:"file_path"`
					LibraryID string `json:"library_id"`
				} `json:"versions"`
			} `json:"items"`
			Page *page `json:"page"`
		}
		if err := h.do(ctx, http.MethodGet, "/api/v2/admin/catalog/items", q, nil, &body); err != nil {
			return nil, err
		}
		if body.Items == nil {
			return nil, errors.New("Silo catalog page has no items array")
		}
		for _, item := range *body.Items {
			for _, v := range item.Versions {
				if v.FilePath == remote && v.LibraryID == lib.LibraryID && v.FileID != "" && !seen[v.FileID] {
					seen[v.FileID] = true
					out = append(out, File{ID: v.FileID, Path: local, Asset: item.ContentID})
				}
			}
		}
		if body.Page == nil || !body.Page.HasMore {
			return out, nil
		}
		if body.Page.NextCursor == "" {
			return nil, errors.New("Silo catalog page is inconsistent")
		}
		q.Set("cursor", body.Page.NextCursor)
	}
	return nil, errors.New("Silo catalog listing exceeded the page bound")
}

// Observe returns decoded playback evidence for one exact Silo file from
// finalized, measured playback history. Asset is left empty; the coordinator
// binds it from the file ID it confirmed for that publication.
func (h *HTTP) Observe(ctx context.Context, fileID string, k acquire.EvidenceKind) (acquire.Evidence, error) {
	if k != acquire.Decoded || fileID == "" {
		return acquire.Evidence{}, nil
	}
	q := url.Values{"limit": {"200"}, "ended_after": {h.now().Add(-h.playback).UTC().Format(time.RFC3339)}}
	best := 0.0
	for i := 0; i < h.pages; i++ {
		var body struct {
			Items *[]struct {
				MediaFileID string   `json:"media_file_id"`
				Measured    bool     `json:"measured"`
				Played      *float64 `json:"played_seconds"`
			} `json:"items"`
			Page *page `json:"page"`
		}
		if err := h.do(ctx, http.MethodGet, "/api/v2/admin/playback-history", q, nil, &body); err != nil {
			return acquire.Evidence{}, err
		}
		if body.Items == nil {
			return acquire.Evidence{}, errors.New("Silo playback page has no items array")
		}
		for _, row := range *body.Items {
			if row.MediaFileID == fileID && row.Measured && row.Played != nil && *row.Played > best {
				best = *row.Played
			}
		}
		if body.Page == nil || !body.Page.HasMore {
			break
		}
		if body.Page.NextCursor == "" {
			return acquire.Evidence{}, errors.New("Silo playback page is inconsistent")
		}
		q.Set("cursor", body.Page.NextCursor)
	}
	if best < 1 {
		return acquire.Evidence{}, nil
	}
	return acquire.Evidence{Kind: acquire.Decoded, DecodedMS: int(best * 1000)}, nil
}

var _ Client = (*HTTP)(nil)
