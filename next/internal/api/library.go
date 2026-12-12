package api

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
	"github.com/cineforgarr/cineforgarr/next/internal/virtualimport"
)

// PriorityManual is used for operator-requested searches so they run ahead
// of automatic backlog work.
const PriorityManual = 90

type Overview struct {
	Movies   map[string]int `json:"movies"`
	Series   int            `json:"series"`
	Episodes struct {
		Aired     int `json:"aired"`
		Available int `json:"available"`
	} `json:"episodes"`
	Queue             map[string]int           `json:"queue"`
	Interventions     int                      `json:"interventions"`
	IndexersEnabled   int                      `json:"indexers_enabled"`
	IndexersTotal     int                      `json:"indexers_total"`
	OpenIncident      *acquire.StorageIncident `json:"open_incident,omitempty"`
	Pauses            map[string]string        `json:"pauses"`
	CredentialsSealed bool                     `json:"credentials_encrypted"`
}

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 || id > 1<<31-1 {
		return 0, badRequest("invalid identifier")
	}
	return id, nil
}

func (s *Server) overview(r *http.Request) (Overview, error) {
	ctx, now := r.Context(), s.now()
	var o Overview
	o.Movies = map[string]int{}
	ms, err := s.Acquire.MovieSummaries(ctx, now)
	if err != nil {
		return o, err
	}
	for _, m := range ms {
		o.Movies[m.Status]++
	}
	series, err := s.Acquire.SeriesSummaries(ctx, now)
	if err != nil {
		return o, err
	}
	o.Series = len(series)
	for _, v := range series {
		o.Episodes.Aired += v.Aired
		o.Episodes.Available += v.AiredAvailable
	}
	o.Queue = map[string]int{}
	tasks, err := s.Scheduler.Tasks(ctx, []scheduler.State{scheduler.Queued, scheduler.Leased, scheduler.Intervention}, 1000)
	if err != nil {
		return o, err
	}
	for _, t := range tasks {
		if t.State == scheduler.Intervention {
			o.Interventions++
			continue
		}
		o.Queue[string(t.State)]++
	}
	idx, err := s.Acquire.Indexers(ctx)
	if err != nil {
		return o, err
	}
	o.IndexersTotal = len(idx)
	for _, i := range idx {
		if i.Enabled {
			o.IndexersEnabled++
		}
	}
	inc, err := s.Acquire.StorageIncidents(ctx, 1)
	if err != nil {
		return o, err
	}
	if len(inc) == 1 && inc[0].ClosedAt == 0 {
		o.OpenIncident = &inc[0]
	}
	if o.Pauses, err = s.Scheduler.Pauses(ctx); err != nil {
		return o, err
	}
	o.CredentialsSealed = s.Vault != nil && s.Vault.Encrypted()
	return o, nil
}

type MovieDetail struct {
	acquire.MovieSummary
	History []acquire.MovieHistoryEvent `json:"history"`
}

type MoviePatch struct {
	Monitored *bool   `json:"monitored"`
	Profile   *string `json:"profile"`
	Root      *string `json:"root"`
}

func (s *Server) findMovie(r *http.Request, id int64) (acquire.MovieSummary, error) {
	all, err := s.Acquire.MovieSummaries(r.Context(), s.now())
	if err != nil {
		return acquire.MovieSummary{}, err
	}
	i := slices.IndexFunc(all, func(m acquire.MovieSummary) bool { return m.TMDBID == id })
	if i < 0 {
		return acquire.MovieSummary{}, sql.ErrNoRows
	}
	return all[i], nil
}

func (s *Server) libraryRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/acquisitions", func(w http.ResponseWriter, r *http.Request) {
		out, err := s.Acquire.OperatorAcquisitions(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
	// Resume a post-receipt job after the cause of its intervention was
	// corrected. Never re-sends; earlier stages require reconciliation.
	m.HandleFunc("POST /api/v1/acquisitions/{id}/resume", func(w http.ResponseWriter, r *http.Request) {
		id, err := pathID(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		var body struct {
			Confirm bool `json:"confirm"`
		}
		if !decode(w, r, &body) {
			return
		}
		if !body.Confirm {
			s.fail(w, r, badRequest("explicit confirmation required"))
			return
		}
		st, err := s.Acquire.ResumeIntervention(r.Context(), id, s.now())
		if errors.Is(err, acquire.ErrResumeUnsafe) {
			writeError(w, http.StatusConflict, acquire.ErrResumeUnsafe.Error())
			return
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"acquisition": id, "state": st})
	})
	// Resume an operator TV batch that holds a receipt; the worker re-reads
	// that receipt and never re-sends.
	m.HandleFunc("POST /api/v1/series-acquisitions/{id}/resume", func(w http.ResponseWriter, r *http.Request) {
		id, err := pathID(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		var body struct {
			Confirm bool `json:"confirm"`
		}
		if !decode(w, r, &body) {
			return
		}
		if !body.Confirm {
			s.fail(w, r, badRequest("explicit confirmation required"))
			return
		}
		recovered := 0
		if s.ReleaseFlow != nil {
			// Publications stuck after a failed check are restored only when
			// every definitive check passes again.
			recovered, err = s.ReleaseFlow.ResumeTV(r.Context(), id, s.now())
		} else {
			err = s.Acquire.ResumeOperatorTV(r.Context(), id, s.now())
		}
		if errors.Is(err, acquire.ErrResumeUnsafe) {
			writeError(w, http.StatusConflict, acquire.ErrResumeUnsafe.Error())
			return
		}
		if errors.Is(err, virtualimport.ErrIntervention) || errors.Is(err, virtualimport.ErrCollision) {
			writeError(w, http.StatusConflict, "a previously imported publication could not be verified; the batch remains held")
			return
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"batch": id, "state": "pending", "recovered_publications": recovered})
	})
	m.HandleFunc("POST /api/v1/movies", func(w http.ResponseWriter, r *http.Request) {
		if s.MovieMetadata == nil {
			writeError(w, http.StatusConflict, "movie metadata source is not configured")
			return
		}
		var body struct {
			ID        int64  `json:"id"`
			Profile   string `json:"profile"`
			Monitored bool   `json:"monitored"`
			Root      string `json:"root"`
			// Destination names a storage destination; empty means the default.
			Destination string `json:"destination"`
		}
		if !decode(w, r, &body) {
			return
		}
		root, err := s.resolveDestination(r.Context(), "movie", body.Destination, body.Root)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if !movies.ValidTMDBID(body.ID) {
			s.fail(w, r, badRequest("invalid movie ID"))
			return
		}
		ctx := r.Context()
		if _, err := s.Acquire.Profile(ctx, body.Profile); err != nil {
			s.fail(w, r, err)
			return
		}
		md, err := s.MovieMetadata.MovieDetails(ctx, body.ID)
		if err == nil && md.TMDBID != body.ID {
			err = movies.ErrIdentityConflict
		}
		if err == nil {
			err = s.Acquire.AddOperatorMovie(ctx, md, body.Profile, root, body.Monitored, s.now())
		}
		if errors.Is(err, acquire.ErrMigrationEntryExists) {
			writeError(w, http.StatusConflict, "movie already exists or was removed")
			return
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		out, err := s.findMovie(r, body.ID)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusCreated, out)
	})
	m.HandleFunc("GET /api/v1/overview", func(w http.ResponseWriter, r *http.Request) {
		o, err := s.overview(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, o)
	})
	m.HandleFunc("GET /api/v1/profiles", func(w http.ResponseWriter, r *http.Request) {
		ps, err := s.Acquire.Profiles(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, ps)
	})
	m.HandleFunc("GET /api/v1/movies", func(w http.ResponseWriter, r *http.Request) {
		ms, err := s.Acquire.MovieSummaries(r.Context(), s.now())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, ms)
	})
	m.HandleFunc("GET /api/v1/movies/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := pathID(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		sum, err := s.findMovie(r, id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		h, err := s.Acquire.MovieHistory(r.Context(), id, 100)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if h == nil {
			h = []acquire.MovieHistoryEvent{}
		}
		writeJSON(w, http.StatusOK, MovieDetail{MovieSummary: sum, History: h})
	})
	m.HandleFunc("PATCH /api/v1/movies/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := pathID(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		var p MoviePatch
		if !decode(w, r, &p) {
			return
		}
		cur, err := s.findMovie(r, id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if p.Monitored == nil && p.Profile == nil && p.Root == nil {
			writeJSON(w, http.StatusOK, cur)
			return
		}
		var profile, root string
		if p.Profile != nil {
			profile = *p.Profile
		}
		if p.Root != nil {
			root = *p.Root
		}
		if (p.Profile != nil && profile == "") || (p.Root != nil && root == "") {
			s.fail(w, r, badRequest("profile and root keys cannot be empty"))
			return
		}
		if err := s.Acquire.UpdateMovies(r.Context(), []int64{id}, p.Monitored, profile, root); err != nil {
			if errors.Is(err, acquire.ErrDestinationBound) {
				s.fail(w, r, err)
				return
			}
			s.fail(w, r, errors.Join(errBadRequest, err))
			return
		}
		sum, err := s.findMovie(r, id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, sum)
	})
	m.HandleFunc("PATCH /api/v1/movies/bulk", func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			IDs       []int64 `json:"ids"`
			Monitored *bool   `json:"monitored"`
			Profile   string  `json:"profile"`
		}
		if !decode(w, r, &p) {
			return
		}
		if err := s.Acquire.UpdateMovies(r.Context(), p.IDs, p.Monitored, p.Profile, ""); err != nil {
			s.fail(w, r, errors.Join(errBadRequest, err))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("DELETE /api/v1/movies/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := pathID(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if _, err := s.findMovie(r, id); err != nil {
			s.fail(w, r, err)
			return
		}
		// Removal is non-destructive: links, media and history are kept.
		if err := s.Acquire.RemoveMovie(r.Context(), id, s.now()); err != nil {
			s.fail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	m.HandleFunc("POST /api/v1/movies/{id}/search", func(w http.ResponseWriter, r *http.Request) {
		if s.AcquisitionUnavailable {
			writeError(w, http.StatusConflict, "acquisition worker is not enabled")
			return
		}
		id, err := pathID(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		sum, err := s.findMovie(r, id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if !movies.ValidTMDBID(id) {
			s.fail(w, r, badRequest("invalid movie"))
			return
		}
		s.enqueue(w, r, scheduler.Task{Kind: scheduler.KindMovieSearch, Subject: fmt.Sprintf("movie:%d", id),
			Library: sum.Root, Rule: sum.Profile, Origin: "manual", Priority: PriorityManual})
	})
	m.HandleFunc("POST /api/v1/series", func(w http.ResponseWriter, r *http.Request) {
		if s.SeriesMetadata == nil || !s.virtualRuntime() {
			writeError(w, http.StatusConflict, "no virtual television library is configured")
			return
		}
		var body struct {
			ID          int64                 `json:"id"`
			Profile     string                `json:"profile"`
			Monitoring  television.Monitoring `json:"monitoring"`
			Root        string                `json:"root"`
			Destination string                `json:"destination"`
		}
		if !decode(w, r, &body) {
			return
		}
		root, err := s.resolveDestination(r.Context(), "series", body.Destination, body.Root)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if !television.ValidID(body.ID) {
			s.fail(w, r, badRequest("invalid series ID"))
			return
		}
		ctx := r.Context()
		if _, err := s.Acquire.Profile(ctx, body.Profile); err != nil {
			s.fail(w, r, err)
			return
		}
		md, err := s.SeriesMetadata.SeriesDetails(ctx, body.ID)
		if err == nil && md.TMDBID != body.ID {
			err = television.ErrIdentityConflict
		}
		if err == nil {
			err = s.Acquire.AddEmptyFixtureSeries(ctx, md, body.Profile, root, body.Monitoring, s.now())
		}
		switch {
		case errors.Is(err, acquire.ErrMigrationEntryExists):
			writeError(w, http.StatusConflict, "series already exists")
			return
		case errors.Is(err, television.ErrInvalidMonitoring):
			s.fail(w, r, badRequest("invalid monitoring preferences"))
			return
		case err != nil:
			s.fail(w, r, err)
			return
		}
		out, err := s.Acquire.SeriesDetail(ctx, body.ID, s.now())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusCreated, out)
	})
	m.HandleFunc("GET /api/v1/series", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Acquire.SeriesSummaries(r.Context(), s.now())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, v)
	})
	m.HandleFunc("GET /api/v1/series/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := pathID(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		d, err := s.Acquire.SeriesDetail(r.Context(), id, s.now())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, d)
	})
	m.HandleFunc("PUT /api/v1/series/{id}/monitoring", func(w http.ResponseWriter, r *http.Request) {
		id, err := pathID(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		var mon television.Monitoring
		if !decode(w, r, &mon) {
			return
		}
		if err := mon.Validate(); err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		if _, err := s.Acquire.SeriesMonitoring(r.Context(), id); err != nil {
			s.fail(w, r, err)
			return
		}
		if err := s.Acquire.SetSeriesMonitoring(r.Context(), id, mon); err != nil {
			s.fail(w, r, err)
			return
		}
		d, err := s.Acquire.SeriesDetail(r.Context(), id, s.now())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, d)
	})
	m.HandleFunc("POST /api/v1/series/{id}/search", func(w http.ResponseWriter, r *http.Request) {
		if s.AcquisitionUnavailable {
			writeError(w, http.StatusConflict, "acquisition worker is not enabled")
			return
		}
		id, err := pathID(r)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		b, err := s.Acquire.Backlog(r.Context(), s.now())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if b.Suspended {
			s.fail(w, r, errors.Join(errConflict, errors.New("a storage incident is open; searches are suspended")))
			return
		}
		var tasks []scheduler.Task
		for _, season := range b.Seasons {
			if season.Series == id {
				tasks = append(tasks, scheduler.Task{Kind: scheduler.KindEpisodeSearch, Subject: fmt.Sprintf("tv:%d:s%02d", id, season.Season),
					Library: season.Root, Rule: season.Profile, Origin: "manual", Priority: PriorityManual})
			}
		}
		if len(tasks) == 0 {
			if s.virtualRuntime() {
				existing, err := s.Scheduler.Tasks(r.Context(), []scheduler.State{scheduler.Queued, scheduler.Leased}, 1000)
				if err != nil {
					s.fail(w, r, err)
					return
				}
				ids := []int64{}
				for _, task := range existing {
					if task.Kind == scheduler.KindEpisodeSearch && strings.HasPrefix(task.Subject, fmt.Sprintf("tv:%d:", id)) {
						ids = append(ids, task.ID)
					}
				}
				if len(ids) > 0 {
					writeJSON(w, http.StatusAccepted, map[string]any{"tasks": ids})
					return
				}
			}
			s.fail(w, r, errors.Join(errConflict, errors.New("no monitored, aired, verified-missing episodes to search")))
			return
		}
		var ids []int64
		for _, t := range tasks {
			id, _, err := s.Scheduler.Enqueue(r.Context(), t, s.now())
			if err != nil {
				s.fail(w, r, s.schedulerErr(err))
				return
			}
			ids = append(ids, id)
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"tasks": ids})
	})
	m.HandleFunc("GET /api/v1/incidents", func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Acquire.StorageIncidents(r.Context(), 50)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if v == nil {
			v = []acquire.StorageIncident{}
		}
		writeJSON(w, http.StatusOK, v)
	})
}

func (s *Server) schedulerErr(err error) error {
	switch {
	case errors.Is(err, scheduler.ErrIntervention):
		return errors.Join(errConflict, err)
	case errors.Is(err, scheduler.ErrInvalidTask):
		return errors.Join(errBadRequest, err)
	}
	return err
}

func (s *Server) enqueue(w http.ResponseWriter, r *http.Request, t scheduler.Task) {
	id, created, err := s.Scheduler.Enqueue(r.Context(), t, s.now())
	if err != nil {
		s.fail(w, r, s.schedulerErr(err))
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"task": id, "created": created})
}
