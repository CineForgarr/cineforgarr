package api

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
	"github.com/cineforgarr/cineforgarr/next/internal/storage"
)

// StorageDestination is a destination with what this server can do with it.
type StorageDestination struct {
	storage.Destination
	// Builtin marks the destination the server provides when none is saved
	// for its storage; saving it with the same key keeps it.
	Builtin bool `json:"builtin"`
	// Available means the running storage adapter serves this destination,
	// so new titles may be placed in it.
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	Titles    int    `json:"titles"`
}

const builtinDestination = "library"

func (s *Server) rootServed(root string) bool {
	if s.VirtualRoutes != nil {
		return slices.Contains(s.VirtualRoutes.Keys(), root)
	}
	return s.virtualRuntime() && root == s.acquisitionRoot()
}

func (s *Server) rootReady(root string) bool {
	if s.VirtualRoutes != nil {
		return s.VirtualRoutes.Healthy(root)
	}
	return s.rootServed(root)
}

// titleRoots counts titles per storage root.
func (s *Server) titleRoots(ctx context.Context) (map[string]int, error) {
	out := map[string]int{}
	ms, err := s.Acquire.MovieSummaries(ctx, s.now())
	if err != nil {
		return nil, err
	}
	for _, m := range ms {
		out[m.Root]++
	}
	ss, err := s.Acquire.SeriesSummaries(ctx, s.now())
	if err != nil {
		return nil, err
	}
	for _, x := range ss {
		out[x.Root]++
	}
	return out, nil
}

// destinations lists saved destinations plus a built-in one for the served
// root when no saved destination covers it.
func (s *Server) destinations(ctx context.Context) ([]StorageDestination, error) {
	var saved []storage.Destination
	if s.Storage != nil {
		var err error
		if saved, err = s.Storage.List(); err != nil {
			return nil, err
		}
	}
	counts, err := s.titleRoots(ctx)
	if err != nil {
		return nil, err
	}
	out := []StorageDestination{}
	root := s.acquisitionRoot()
	if s.virtualRuntime() && !slices.ContainsFunc(saved, func(d storage.Destination) bool { return d.Root == root || d.Key == builtinDestination }) {
		label := "Virtual library"
		if root == operatorflow.RootKey {
			label = "Virtual library (synthetic test storage)"
		}
		defaults := slices.Clone(storage.MediaKinds)
		for _, d := range saved {
			defaults = slices.DeleteFunc(defaults, func(m string) bool { return slices.Contains(d.DefaultFor, m) })
		}
		out = append(out, StorageDestination{Builtin: true, Destination: storage.Destination{Key: builtinDestination, Label: label,
			Description: "Streams files on demand from your storage service and publishes them into your library.",
			Kind:        storage.KindVirtual, Root: root, Media: slices.Clone(storage.MediaKinds), DefaultFor: defaults}})
	}
	for _, d := range saved {
		out = append(out, StorageDestination{Destination: d})
	}
	for i := range out {
		d := &out[i]
		d.Titles = counts[d.Root]
		d.Available = s.rootReady(d.Root)
		if !s.rootServed(d.Root) {
			d.Reason = "No running storage service serves this destination, so new titles cannot be placed here. Titles already stored here are not moved."
		} else if !d.Available {
			d.Reason = "The configured virtual storage is temporarily unavailable. Titles are not redirected to another storage root."
		}
	}
	return out, nil
}

// resolveDestination picks the storage root for a new title: the named
// destination, else the legacy root field, else the default for the media.
func (s *Server) resolveDestination(ctx context.Context, media, key, root string) (string, error) {
	if key == "" {
		if err := s.checkAddRoot(root); err != nil {
			return "", err
		}
	}
	list, err := s.destinations(ctx)
	if err != nil {
		return "", err
	}
	for _, d := range list {
		if (key != "" && d.Key == key) ||
			(key == "" && root != "" && d.Root == root) ||
			(key == "" && root == "" && slices.Contains(d.DefaultFor, media) && s.rootServed(d.Root)) {
			switch {
			case key != "" && root != "" && root != d.Root:
				return "", badRequest("destination and root refer to different storage")
			case !d.Holds(media):
				return "", badRequest("that storage destination does not hold this kind of title")
			case !d.Available:
				return "", conflict(d.Reason)
			}
			return d.Root, nil
		}
	}
	if key != "" {
		return "", badRequest("unknown storage destination")
	}
	if root != "" {
		if s.VirtualRoutes != nil && !s.rootReady(root) {
			return "", conflict("the requested virtual storage is unavailable")
		}
		return root, nil
	}
	for _, d := range list {
		if d.Root == s.acquisitionRoot() && s.rootServed(d.Root) {
			if !d.Holds(media) {
				return "", conflict("the running storage destination does not accept this kind of title")
			}
			if !d.Available {
				return "", conflict(d.Reason)
			}
		}
	}
	if s.VirtualRoutes != nil && !s.rootReady(s.acquisitionRoot()) {
		return "", conflict("the default virtual storage is unavailable")
	}
	return s.acquisitionRoot(), nil
}

func conflict(msg string) error { return errors.Join(errConflict, errors.New(msg)) }

func (s *Server) storageRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/storage/destinations", func(w http.ResponseWriter, r *http.Request) {
		out, err := s.destinations(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
	m.HandleFunc("PUT /api/v1/storage/destinations/{key}", func(w http.ResponseWriter, r *http.Request) {
		if s.Storage == nil {
			writeError(w, http.StatusConflict, "storage destinations are not configurable on this server")
			return
		}
		var d storage.Destination
		if !decode(w, r, &d) {
			return
		}
		if d.Key != r.PathValue("key") {
			s.fail(w, r, badRequest("destination key does not match the route"))
			return
		}
		if d.Key == builtinDestination && s.virtualRuntime() && d.Root != s.acquisitionRoot() {
			s.fail(w, r, conflict("the built-in destination key is reserved for the primary root"))
			return
		}
		saved, err := s.Storage.Put(d)
		switch {
		case errors.Is(err, storage.ErrRootChange), errors.Is(err, storage.ErrRootTaken):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, storage.ErrUnsupported), errors.Is(err, storage.ErrInvalid):
			writeError(w, http.StatusBadRequest, err.Error())
		case err != nil:
			s.fail(w, r, err)
		default:
			writeJSON(w, http.StatusOK, saved)
		}
	})
	m.HandleFunc("DELETE /api/v1/storage/destinations/{key}", func(w http.ResponseWriter, r *http.Request) {
		if s.Storage == nil {
			writeError(w, http.StatusConflict, "storage destinations are not configurable on this server")
			return
		}
		err := s.Storage.Delete(r.PathValue("key"), func(root string) (bool, error) {
			counts, err := s.titleRoots(r.Context())
			return counts[root] > 0, err
		})
		switch {
		case errors.Is(err, storage.ErrNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		case errors.Is(err, storage.ErrInUse):
			writeError(w, http.StatusConflict, err.Error())
		case err != nil:
			s.fail(w, r, err)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
}
