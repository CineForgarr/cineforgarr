package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/simulation"
)

func env(name, fallback string) string {
	if v, ok := os.LookupEnv("CF_" + name); ok {
		return v
	}
	if v, ok := os.LookupEnv("NA_" + name); ok {
		return v
	}
	return fallback
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		args = []string{"serve"}
	}
	if args[0] == "operator" && len(args) == 1 {
		return runOperator(ctx)
	}
	valid := map[string]int{"serve": 1, "step": 1, "intent": 2, "show": 2, "pause": 1, "resume": 1, "cancel": 2}
	if valid[args[0]] != len(args) {
		return errors.New("usage: cineforgarr [operator|serve|step|intent tmdb:ID|show ID|pause|resume|cancel ID]")
	}
	mode := env("FIXTURE_SUBMIT", "normal")
	var hook func() error
	switch mode {
	case "normal":
	case "lost":
		hook = func() error { return &acquire.Fault{Class: acquire.Unknown} }
	case "interrupt":
		if args[0] != "step" {
			return errors.New("interrupt injection is only supported by step")
		}
		hook = func() error {
			log.Print("SIMULATION: exiting after fixture receipt commit, before local acknowledgement")
			os.Exit(75)
			return nil
		}
	default:
		return errors.New("CF_FIXTURE_SUBMIT must be normal, lost, or interrupt")
	}
	budget, err := strconv.Atoi(env("DAILY_LIMIT", "3"))
	if err != nil || budget < 1 {
		return errors.New("CF_DAILY_LIMIT must be a positive integer")
	}
	dir := env("DATA_DIR", "./data")
	if dir == "" {
		return errors.New("CF_DATA_DIR must not be empty")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	s, err := acquire.Open(ctx, filepath.Join(dir, "cineforgarr-next.sqlite"))
	if err != nil {
		return err
	}
	defer s.Close()
	b, err := simulation.Open(ctx, filepath.Join(dir, "simulation-remote.sqlite"), hook)
	if err != nil {
		return err
	}
	defer b.Close()
	service, err := acquire.NewService(s, b, simulation.Library{}, acquire.Policy{DailyLimit: budget, MaxChecks: 4, Delay: 2 * time.Second, CallTimeout: 3 * time.Second})
	if err != nil {
		return err
	}
	api := &api{store: s, service: service}
	switch args[0] {
	case "serve":
		return serve(ctx, api)
	case "step":
		active, err := service.Step(ctx)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]bool{"simulated": true, "worked": active})
	case "intent":
		j, created, err := s.Create(ctx, args[1], time.Now())
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"simulated": true, "created": created, "intent": j})
	case "show":
		id, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil {
			return err
		}
		v, err := api.detail(ctx, id)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(v)
	case "pause", "resume":
		return service.Pause(ctx, args[0] == "pause")
	case "cancel":
		id, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil || id < 1 {
			return errors.New("invalid intent ID")
		}
		return service.Cancel(ctx, id)
	}
	panic("validated command")
}

type api struct {
	store   *acquire.Store
	service *acquire.Service
}

func (a *api) detail(ctx context.Context, id int64) (map[string]any, error) {
	j, h, attempts, err := a.store.DetailWithAttempts(ctx, id)
	if err != nil {
		return nil, err
	}
	return map[string]any{"simulated": true, "intent": j, "history": h, "attempts": attempts}, nil
}

func respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func fail(w http.ResponseWriter, status int, message string) {
	respond(w, status, map[string]any{"simulated": true, "error": message})
}

func (a *api) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		respond(w, 200, map[string]any{"status": "running", "simulated": true})
	})
	m.HandleFunc("POST /v1/intents", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Movie string `json:"movie"`
		}
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		d.DisallowUnknownFields()
		if d.Decode(&body) != nil || !errors.Is(d.Decode(new(any)), io.EOF) {
			fail(w, 400, "expected one movie JSON object")
			return
		}
		j, created, err := a.store.Create(r.Context(), body.Movie, time.Now())
		if errors.Is(err, acquire.ErrInvalidMovie) {
			fail(w, 400, err.Error())
			return
		}
		if err != nil {
			fail(w, 500, "failed to persist intent")
			return
		}
		status := 200
		if created {
			status = 201
			w.Header().Set("Location", fmt.Sprintf("/v1/intents/%d", j.ID))
		}
		respond(w, status, map[string]any{"simulated": true, "created": created, "intent": j})
	})
	m.HandleFunc("GET /v1/intents/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			fail(w, 400, "invalid intent ID")
			return
		}
		v, err := a.detail(r.Context(), id)
		if errors.Is(err, sql.ErrNoRows) {
			fail(w, 404, "intent not found")
			return
		}
		if err != nil {
			fail(w, 500, "failed to read intent")
			return
		}
		respond(w, 200, v)
	})
	m.HandleFunc("POST /v1/intents/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id < 1 {
			fail(w, 400, "invalid intent ID")
			return
		}
		switch err := a.service.Cancel(r.Context(), id); {
		case errors.Is(err, sql.ErrNoRows):
			fail(w, 404, "intent not found")
		case errors.Is(err, acquire.ErrCancelUnsafe):
			fail(w, 409, "intent cannot be safely canceled")
		case err != nil:
			fail(w, 500, "failed to cancel intent")
		default:
			respond(w, 200, map[string]bool{"simulated": true, "canceled": true})
		}
	})
	for _, action := range []string{"pause", "resume"} {
		m.HandleFunc("POST /v1/"+action, func(w http.ResponseWriter, r *http.Request) {
			pause := action == "pause"
			if err := a.service.Pause(r.Context(), pause); err != nil {
				fail(w, 500, "failed to change pause")
				return
			}
			respond(w, 200, map[string]bool{"simulated": true, "paused": pause})
		})
	}
	a.addMovieRoutes(m)
	return m
}

func serve(ctx context.Context, a *api) error {
	srv := &http.Server{Addr: env("LISTEN", "127.0.0.1:8098"), Handler: a.routes(),
		ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 15 * time.Second}
	listener, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return err
	}
	log.Printf("SIMULATION ONLY: listening on %s", listener.Addr())
	httpDone := make(chan error, 1)
	go func() { httpDone <- srv.Serve(listener) }()
	workerCtx, stop := context.WithCancel(ctx)
	defer stop()
	workDone := make(chan error, 1)
	go func() {
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-workerCtx.Done():
				workDone <- nil
				return
			case <-tick.C:
				if _, err := a.service.Step(workerCtx); err != nil {
					workDone <- err
					return
				}
			}
		}
	}()
	var result error
	var workerFinished bool
	select {
	case <-ctx.Done():
	case result = <-httpDone:
	case result = <-workDone:
		workerFinished = true
	}
	stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		_ = srv.Close()
		result = errors.Join(result, err)
	}
	if !workerFinished {
		if err := <-workDone; !errors.Is(err, context.Canceled) {
			result = errors.Join(result, err)
		}
	}
	return result
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}
