package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"bytes"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/infrastructure"
	"github.com/cineforgarr/cineforgarr/next/internal/mediaprobe"
	"github.com/cineforgarr/cineforgarr/next/internal/operatorflow"
)

// liveWorld emulates the pinned provider contracts on loopback: TMDB v3,
// a Newznab indexer, InfiniDysk's SAB API (v2.1.0) and Silo's v2 admin API.
// Completed jobs are directories of symlinks into a "mount" of real,
// generated MP4 files, which is how InfiniDysk materializes a release.
type liveWorld struct {
	t       *testing.T
	mu      sync.Mutex
	links   string // storage_local
	content string // the simulated mount
	remote  string // storage_remote as InfiniDysk reports it
	media   map[string][]string

	loseNextAdd bool
	materialize bool
	adds        []string // release names submitted
	jobs        map[string]*liveJob
	gets        int
	scans       []map[string]string
	catalog     map[string]catalogEntry // silo path -> entry
	playback    bool
	scanDenied  bool

	// Extra movies: TMDB id -> {title, release date}, and their releases
	// (title, guid) in indexer order.
	movies   map[string][2]string
	releases map[string][][2]string
	// Fault injection.
	getFailures map[string]int  // guid -> remaining 429s on t=get
	folderGone  map[string]bool // release -> report FolderGone once
	rejectFirst string          // first job of a release with this prefix fails definitively
	rejected    string
	loseScans   int             // scans that are applied but answered with 503
	authFail    map[string]bool // tmdbid -> movie search answers 401
	nzbGets     map[string]int
}

type liveJob struct {
	id, filename, release, dir string
	done                       bool
}

type catalogEntry struct{ library, fileID string }

var nzbName = regexp.MustCompile(`<meta type="name">([a-z0-9-]+)</meta>`)

func (w *liveWorld) tmdb(rw http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer tmdb-token" {
		http.Error(rw, `{"status_code":7}`, http.StatusUnauthorized)
		return
	}
	rw.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/3/movie/700001":
		fmt.Fprint(rw, `{"id":700001,"title":"Alpha Harbor","original_title":"Alpha Harbor","release_date":"2021-05-01","imdb_id":"tt9000001","external_ids":{"imdb_id":"tt9000001"},"alternative_titles":{"titles":[]}}`)
		return
	case "/3/tv/700002", "/3/tv/700002/season/1":
	default:
		w.mu.Lock()
		m, ok := w.movies[strings.TrimPrefix(r.URL.Path, "/3/movie/")]
		w.mu.Unlock()
		if !ok {
			http.NotFound(rw, r)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/3/movie/")
		fmt.Fprintf(rw, `{"id":%s,"title":%q,"original_title":%q,"release_date":%q,"imdb_id":"tt8%s","external_ids":{"imdb_id":"tt8%s"},"alternative_titles":{"titles":[]}}`,
			id, m[0], m[0], m[1], id, id)
		return
	}
	switch r.URL.Path {
	case "/3/tv/700002":
		fmt.Fprint(rw, `{"id":700002,"name":"Alpha Coast","status":"Ended","first_air_date":"2020-01-01","external_ids":{"tvdb_id":81001},"seasons":[{"season_number":1,"episode_count":3}]}`)
	case "/3/tv/700002/season/1":
		fmt.Fprint(rw, `{"season_number":1,"episodes":[{"id":1,"episode_number":1,"season_number":1,"name":"One","air_date":"2020-01-01"},{"id":2,"episode_number":2,"season_number":1,"name":"Two","air_date":"2020-01-08"},{"id":3,"episode_number":3,"season_number":1,"name":"Three","air_date":"2020-01-15"}]}`)
	default:
		http.NotFound(rw, r)
	}
}

func (w *liveWorld) newznab(rw http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("apikey") != "nzb-key" {
		rw.WriteHeader(http.StatusUnauthorized)
		return
	}
	rw.Header().Set("Content-Type", "application/xml")
	item := func(title, guid string) {
		fmt.Fprintf(rw, `<item><title>%s</title><guid isPermaLink="false">%s</guid><enclosure url="http://%s/api?t=get&amp;id=%s" length="1048576" type="application/x-nzb"/></item>`, title, guid, r.Host, guid)
	}
	switch q.Get("t") {
	case "caps":
		fmt.Fprint(rw, `<caps><searching><movie-search available="yes" supportedParams="tmdbid"/><tv-search available="yes" supportedParams="q,tvdbid,season,ep"/></searching></caps>`)
	case "movie":
		w.mu.Lock()
		deny, extra := w.authFail[q.Get("tmdbid")], w.releases[q.Get("tmdbid")]
		w.mu.Unlock()
		if deny {
			rw.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(rw, `<error code="100" description="Incorrect user credentials"/>`)
			return
		}
		fmt.Fprint(rw, "<rss><channel>")
		if q.Get("tmdbid") == "700001" {
			item("Alpha.Harbor.2021.1080p.WEB-DL.H264", "alpha-harbor-2021")
		}
		for _, rel := range extra {
			item(rel[0], rel[1])
		}
		fmt.Fprint(rw, "</channel></rss>")
	case "tvsearch":
		fmt.Fprint(rw, "<rss><channel>")
		if q.Get("tvdbid") == "81001" && q.Get("season") == "1" && q.Get("ep") == "" {
			item("Alpha.Coast.S01.1080p.WEB-DL.H264", "alpha-coast-s01")
		}
		if q.Get("tvdbid") == "81001" && q.Get("season") == "1" && q.Get("ep") == "2" {
			if _, ok := w.media["alpha-coast-s01e02"]; ok {
				item("Alpha.Coast.S01E02.1080p.WEB-DL.H264", "alpha-coast-s01e02")
			}
		}
		fmt.Fprint(rw, "</channel></rss>")
	case "get":
		id := q.Get("id")
		w.mu.Lock()
		w.gets++
		if w.nzbGets == nil {
			w.nzbGets = map[string]int{}
		}
		w.nzbGets[id]++
		fail := w.getFailures[id] > 0
		if fail {
			w.getFailures[id]--
		}
		w.mu.Unlock()
		if fail {
			// A grab limit: the indexer refuses the download for one second.
			rw.Header().Set("Retry-After", "1")
			http.Error(rw, "grab limit reached", http.StatusTooManyRequests)
			return
		}
		if _, ok := w.media[id]; !ok {
			http.NotFound(rw, r)
			return
		}
		fmt.Fprintf(rw, `<?xml version="1.0" encoding="utf-8"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><head><meta type="name">%s</meta></head><file poster="fixture" date="1700000000" subject="%s"><groups><group>alt.binaries.test</group></groups><segments><segment bytes="1024" number="1">%s@fixture.invalid</segment></segments></file></nzb>`, id, id, id)
	default:
		http.Error(rw, "unsupported", http.StatusBadRequest)
	}
}

// materializeLocked turns a queued job into a completed links directory.
func (w *liveWorld) materializeLocked(j *liveJob) {
	if j.done || !w.materialize {
		return
	}
	dir := filepath.Join(w.links, j.dir)
	for _, rel := range w.media[j.release] {
		link := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			w.t.Error(err)
		}
		if err := os.Symlink(filepath.Join(w.content, j.release, rel), link); err != nil {
			w.t.Error(err)
		}
	}
	j.done = true
}

func (w *liveWorld) sab(rw http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("apikey") != "idk-key" || q.Get("output") != "json" {
		rw.WriteHeader(http.StatusForbidden)
		return
	}
	rw.Header().Set("Content-Type", "application/json")
	w.mu.Lock()
	defer w.mu.Unlock()
	slots := func(mode string, match func(*liveJob) bool) {
		var out []map[string]any
		for _, j := range w.jobs {
			if !match(j) {
				continue
			}
			s := map[string]any{"nzo_id": j.id, "filename": j.filename}
			if mode == "history" {
				s["nzb_name"], s["status"], s["storage"] = j.filename, "Completed", w.remote+"/"+j.dir
			}
			out = append(out, s)
		}
		if out == nil {
			out = []map[string]any{}
		}
		json.NewEncoder(rw).Encode(map[string]any{mode: map[string]any{"slots": out, "noofslots": len(out)}})
	}
	switch q.Get("mode") {
	case "addfile":
		if r.Method != http.MethodPost || r.ParseMultipartForm(1<<20) != nil {
			http.Error(rw, "bad", http.StatusBadRequest)
			return
		}
		f, hdr, err := r.FormFile("name")
		if err != nil {
			http.Error(rw, "no file", http.StatusBadRequest)
			return
		}
		body, _ := io.ReadAll(f)
		m := nzbName.FindSubmatch(body)
		if m == nil {
			http.Error(rw, `{"status":false,"error":"invalid nzb"}`, http.StatusUnprocessableEntity)
			return
		}
		var u [16]byte
		rand.Read(u[:])
		id := fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
		j := &liveJob{id: id, filename: hdr.Filename, release: string(m[1]), dir: strings.TrimSuffix(hdr.Filename, ".nzb")}
		w.jobs[id] = j
		w.adds = append(w.adds, j.release)
		if w.loseNextAdd {
			w.loseNextAdd = false
			http.Error(rw, "gateway lost", http.StatusBadGateway)
			return
		}
		fmt.Fprintf(rw, `{"status":true,"nzo_ids":[%q]}`, id)
	case "queue":
		search := q.Get("search")
		slots("queue", func(j *liveJob) bool { return !j.done && strings.Contains(j.filename, search) })
	case "history":
		if id := q.Get("nzo_ids"); id != "" {
			j, ok := w.jobs[id]
			if ok {
				w.materializeLocked(j)
			}
			if ok && j.done && (w.folderGone[j.release] || (w.rejectFirst != "" && strings.HasPrefix(j.release, w.rejectFirst) && (w.rejected == "" || w.rejected == j.id))) {
				msg := "Repair failed, not enough repair blocks"
				if w.folderGone[j.release] {
					msg, w.folderGone[j.release] = "Download folder no longer exists.", false
				} else {
					w.rejected = j.id
				}
				json.NewEncoder(rw).Encode(map[string]any{"history": map[string]any{"noofslots": 1, "slots": []map[string]any{{
					"nzo_id": j.id, "nzb_name": j.filename, "status": "Failed", "fail_message": msg, "storage": ""}}}})
				return
			}
			slots("history", func(j *liveJob) bool { return j.id == id && j.done })
			return
		}
		search := q.Get("search")
		slots("history", func(j *liveJob) bool { return j.done && strings.Contains(j.filename, search) })
	default:
		http.Error(rw, "unsupported", http.StatusBadRequest)
	}
}

func (w *liveWorld) silo(rw http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer sa_alpha" {
		http.Error(rw, `{"title":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	rw.Header().Set("Content-Type", "application/json")
	w.mu.Lock()
	defer w.mu.Unlock()
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v2/scan/capabilities":
		if w.scanDenied {
			http.Error(rw, `{"title":"permission_denied"}`, http.StatusForbidden)
			return
		}
		fmt.Fprint(rw, `{"revision":"r1","state":"available","allowed":true}`)
	case "GET /api/v2/admin/catalog/capabilities":
		fmt.Fprint(rw, `{"item_listing":true,"item_file_paths":true,"revision":"r2","state":"available","allowed":true}`)
	case "GET /api/v2/admin/playback-history/capabilities":
		fmt.Fprint(rw, `{"available":true,"watch_measurement":true,"revision":"r3","state":"available","allowed":true}`)
	case "POST /api/v2/scan":
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.t.Error(err)
		}
		w.scans = append(w.scans, body)
		if _, ok := w.catalog[body["path"]]; !ok {
			w.catalog[body["path"]] = catalogEntry{library: body["library_id"], fileID: strconv.Itoa(100 + len(w.catalog))}
		}
		if w.loseScans > 0 {
			w.loseScans--
			http.Error(rw, `{"title":"upstream timeout"}`, http.StatusServiceUnavailable)
			return
		}
		rw.WriteHeader(http.StatusAccepted)
		fmt.Fprintf(rw, `{"status":"accepted","mode":"file","library_id":%q}`, body["library_id"])
	case "GET /api/v2/admin/catalog/items":
		lib := r.URL.Query().Get("library_id")
		items := []map[string]any{}
		for p, e := range w.catalog {
			if e.library != lib {
				continue
			}
			items = append(items, map[string]any{"content_id": "item-" + e.fileID, "type": "movie", "title": "x", "library_ids": []string{lib},
				"added_at": time.Now().UTC().Format(time.RFC3339), "versions": []map[string]string{{"file_id": e.fileID, "library_id": lib, "file_path": p}}})
		}
		json.NewEncoder(rw).Encode(map[string]any{"items": items, "page": map[string]any{"has_more": false}})
	case "GET /api/v2/admin/playback-history":
		items := []map[string]any{}
		for _, e := range w.catalog {
			if !w.playback {
				break
			}
			// Private session fields are present upstream and must be ignored.
			items = append(items, map[string]any{"session_id": "s", "username": "private", "client_ip": "10.0.0.2",
				"media_file_id": e.fileID, "measured": true, "played_seconds": 3.5})
		}
		json.NewEncoder(rw).Encode(map[string]any{"items": items, "page": map[string]any{"has_more": false}})
	default:
		http.NotFound(rw, r)
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func writePrivate(t *testing.T, p string, data []byte) {
	t.Helper()
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// liveHarness is a live-mode operator wired to loopback contract emulators.
type liveHarness struct {
	w             *liveWorld
	library, data string
	servers       map[string]*httptest.Server
	call          func(method, route string, in any, status int, out any)
	start         func(first bool)
	stop          func()
	login         func()
	wait          func(label string, pred func() bool)
}

// newLiveHarness creates isolated directories, the generated media "mount",
// secret files and CF_LIVE_CONFIG, then sets up the operator: account,
// egress-checked indexer, profile and manual virtual onboarding.
func newLiveHarness(t *testing.T, w *liveWorld) *liveHarness {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w.t, w.links, w.content, w.remote = t, filepath.Join(base, "links"), filepath.Join(base, "mount"), "/downloads/links"
	w.jobs, w.catalog = map[string]*liveJob{}, map[string]catalogEntry{}
	probe := filepath.Join("..", "..", "internal", "mediaprobe", "testdata")
	for release, files := range w.media {
		for i, rel := range files {
			// The first file of a movie release is the 4 s feature.
			src := "episode.mp4"
			if i == 0 && !strings.Contains(release, "-s0") {
				src = "feature.mp4"
			}
			copyFile(t, filepath.Join(probe, src), filepath.Join(w.content, release, rel))
		}
	}
	library := filepath.Join(base, "library")
	data := filepath.Join(base, "data")
	for _, d := range []string{w.links, library, data} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	servers := map[string]*httptest.Server{}
	for name, h := range map[string]http.HandlerFunc{"tmdb": w.tmdb, "newznab": w.newznab, "sab": w.sab, "silo": w.silo} {
		s := httptest.NewServer(h)
		t.Cleanup(s.Close)
		servers[name] = s
	}
	var hosts []map[string]any
	for _, s := range servers {
		port, _ := strconv.Atoi(strings.TrimPrefix(s.URL, "http://127.0.0.1:"))
		hosts = append(hosts, map[string]any{"host": "127.0.0.1", "port": port, "private_http": true})
	}
	secrets := filepath.Join(base, "secrets")
	if err := os.Mkdir(secrets, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]string{"tmdb": "tmdb-token", "idk": "idk-key", "silo": "sa_alpha"} {
		writePrivate(t, filepath.Join(secrets, name), []byte(v+"\n"))
	}
	conf := map[string]any{
		"root":       "alpha-virtual",
		"egress":     hosts,
		"tmdb":       map[string]string{"endpoint": servers["tmdb"].URL, "token_file": filepath.Join(secrets, "tmdb")},
		"infinidysk": map[string]string{"endpoint": servers["sab"].URL + "/api", "api_key_file": filepath.Join(secrets, "idk")},
		"silo": map[string]any{"endpoint": servers["silo"].URL, "api_key_file": filepath.Join(secrets, "silo"), "libraries": []map[string]string{
			{"local_root": filepath.Join(library, "movies"), "silo_root": "/media/movies", "library_id": "1"},
			{"local_root": filepath.Join(library, "tv"), "silo_root": "/media/tv", "library_id": "2"}}},
		"storage": map[string]any{"library_dir": library, "storage_remote": w.remote, "storage_local": w.links,
			"source_roots": []string{w.links, w.content}, "mount_probe": w.content},
		"limits": map[string]int{"daily_submissions": 5, "poll_seconds": 10, "max_checks": 400},
	}
	raw, _ := json.Marshal(conf)
	liveFile := filepath.Join(secrets, "live.json")
	writePrivate(t, liveFile, raw)
	// Library media directories must exist and be empty when adopted.
	for _, d := range []string{"movies", "tv"} {
		if err := os.Mkdir(filepath.Join(library, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cfg := operatorConfig{DataDir: data, Interval: 110 * time.Millisecond, Automation: true, LiveConfig: liveFile}
	cfg.resourceSample = func(context.Context, *acquire.Store, string) infrastructure.Sample {
		free := uint64(40)
		return infrastructure.Sample{Observed: true, DataDiskFreeGiB: &free}
	}
	cfg.liveTune = func(c *operatorflow.LiveConfig) { c.Policy.Delay = 60 * time.Millisecond }

	h := &liveHarness{w: w, library: library, data: data, servers: servers}
	addr, apiBase, csrf, token := "127.0.0.1:0", "", "", ""
	h.stop = func() {}
	t.Cleanup(func() { h.stop() })
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	call := func(method, route string, in any, status int, out any) {
		t.Helper()
		var body io.Reader
		if in != nil {
			b, _ := json.Marshal(in)
			body = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, apiBase+"/api/v1"+route, body)
		if in != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		payload, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if resp.StatusCode != status {
			t.Fatalf("%s %s: HTTP %d want %d; %s", method, route, resp.StatusCode, status, payload)
		}
		if out != nil {
			if err := json.Unmarshal(payload, out); err != nil {
				t.Fatal(err)
			}
		}
	}
	start := func(first bool) {
		t.Helper()
		socket, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		addr, apiBase = socket.Addr().String(), "http://"+socket.Addr().String()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		secret := make(chan string, 1)
		go func() { done <- runOperatorOn(ctx, cfg, socket, func(s string) { secret <- s }) }()
		h.stop = func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("operator stopped: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Error("operator did not shut down")
			}
			h.stop = func() {}
		}
		if first {
			select {
			case token = <-secret:
			case err := <-done:
				t.Fatalf("operator failed to start: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("operator setup not available")
			}
		}
	}
	password := map[string]string{"username": "warden", "password": "live-alpha-strong-password"}
	login := func() {
		t.Helper()
		var session struct{ CSRF string }
		call("POST", "/session", password, http.StatusOK, &session)
		csrf = session.CSRF
	}
	wait := func(label string, pred func() bool) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for !pred() {
			if time.Now().After(deadline) {
				var acq, hist, ix any
				call("GET", "/acquisitions", nil, http.StatusOK, &acq)
				call("GET", "/indexers/alpha-nzb/history", nil, http.StatusOK, &hist)
				call("GET", "/indexers", nil, http.StatusOK, &ix)
				t.Logf("indexer history=%v\nindexers=%v", hist, ix)
				w.mu.Lock()
				adds, gets := w.adds, w.gets
				w.mu.Unlock()
				t.Fatalf("timed out waiting for %s; acquisitions=%v adds=%v gets=%d", label, acq, adds, gets)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	h.call, h.start, h.login, h.wait = call, start, login, wait

	start(true)
	call("POST", "/setup", map[string]string{"token": token, "username": password["username"], "password": password["password"]}, http.StatusCreated, nil)
	login()
	var status map[string]any
	call("GET", "/status", nil, http.StatusOK, &status)
	if status["live_acquisition"] != true {
		t.Fatalf("status does not report live acquisition: %v", status)
	}
	// An indexer outside the egress allowlist is refused before any request.
	call("POST", "/indexers", map[string]any{"key": "elsewhere", "label": "Not allowed", "endpoint": "https://203.0.113.9/api",
		"credential": "nzb-key", "daily_request_limit": 100, "movie_search": true}, http.StatusCreated, nil)
	var refused map[string]any
	call("POST", "/indexers/elsewhere/test", nil, http.StatusOK, &refused)
	if refused["outcome"] == "ok" {
		t.Fatalf("non-allowlisted indexer probed: %v", refused)
	}
	call("POST", "/indexers", map[string]any{"key": "alpha-nzb", "label": "Alpha indexer", "endpoint": servers["newznab"].URL + "/api",
		"credential": "nzb-key", "daily_request_limit": 100, "movie_search": true, "tv_search": true}, http.StatusCreated, nil)
	var probeResult map[string]any
	call("POST", "/indexers/alpha-nzb/test", nil, http.StatusOK, &probeResult)
	if probeResult["outcome"] != "ok" {
		t.Fatalf("indexer capability probe: %v", probeResult)
	}
	call("POST", "/indexers/alpha-nzb/enabled", map[string]bool{"enabled": true}, http.StatusNoContent, nil)
	call("PUT", "/profiles/alpha-hd", map[string]any{"key": "alpha-hd", "label": "Alpha HD",
		"selection": map[string]any{"quality_fallback": []string{"1080p"}}}, http.StatusOK, nil)
	var kingdom struct {
		Mode   string
		Review struct{ Revision string }
	}
	call("PUT", "/onboarding/review", map[string]any{"confirm": true, "plan": map[string]string{
		"mode": "manual", "storage": "virtual", "library": "fresh", "discovery": "lists"}}, http.StatusOK, &kingdom)
	call("POST", "/onboarding/activate", map[string]any{"revision": kingdom.Review.Revision, "expected_mode": "shadow", "confirm": true}, http.StatusOK, &kingdom)
	return h
}

// TestOperatorLiveModeVirtualMovieAndSeasonPack drives the real operator in
// live mode (CF_LIVE_CONFIG) through the complete virtual workflow against
// loopback contract emulators. It is contract-emulated, not live-verified.
func TestOperatorLiveModeVirtualMovieAndSeasonPack(t *testing.T) {
	w := &liveWorld{loseNextAdd: true, media: map[string][]string{
		"alpha-harbor-2021": {"Alpha.Harbor.2021.1080p.WEB-DL.H264.mp4", "Sample/alpha.harbor.sample.mp4"},
		"alpha-coast-s01":   {"Alpha.Coast.S01E01-E02.1080p.mp4", "Alpha.Coast.S01E03.1080p.mp4", "Sample/alpha.coast.s01.sample.mp4"},
	}}
	h := newLiveHarness(t, w)
	call, start, stop, login, wait := h.call, h.start, func() { h.stop() }, h.login, h.wait
	library, data := h.library, h.data

	// Movie: metadata from TMDB, search, select, submit (response lost).
	call("POST", "/movies", map[string]any{"id": 700001, "profile": "alpha-hd", "monitored": true}, http.StatusCreated, nil)
	movie := func() acquire.MovieSummary {
		var out acquire.MovieSummary
		call("GET", "/movies/700001", nil, http.StatusOK, &out)
		return out
	}
	if m := movie(); m.Title != "Alpha Harbor" {
		t.Fatalf("canonical metadata not resolved from TMDB: %+v", m)
	}
	var offers operatorflow.Offers
	call("GET", "/movies/700001/releases", nil, http.StatusOK, &offers)
	if len(offers.Ranked) != 1 || offers.Ranked[0].Indexer != "alpha-nzb" || offers.Ranked[0].ID == "" {
		t.Fatalf("expected one eligible reviewed movie release: %+v", offers)
	}
	call("POST", "/movies/700001/releases/select", map[string]any{
		"candidate_id": offers.Ranked[0].ID, "confirm": true,
	}, http.StatusAccepted, nil)
	wait("movie submission reached InfiniDysk", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return len(w.adds) == 1
	})
	// Restart while the receipt is uncertain or in flight: no replay.
	stop()
	start(false)
	login()
	w.mu.Lock()
	w.materialize = true
	w.mu.Unlock()
	wait("movie indexed by Silo", func() bool { s := movie().JobState; return s == "indexed" || s == "accessible" })
	w.mu.Lock()
	w.playback = true
	w.mu.Unlock()
	wait("movie playback evidence", func() bool { return movie().JobState == "sampled_playable" })
	if m := movie(); m.Asset == "" || m.Availability != "available" {
		t.Fatalf("movie library projection: %+v", m)
	}

	// Season pack: multi-episode file plus a single episode and a sample.
	call("POST", "/series", map[string]any{"id": 700002, "profile": "alpha-hd", "monitoring": map[string]any{"mode": "all"}}, http.StatusCreated, nil)
	call("POST", "/series/700002/search", nil, http.StatusAccepted, nil)
	wait("season pack indexed", func() bool {
		var out []acquire.OperatorAcquisition
		call("GET", "/acquisitions", nil, http.StatusOK, &out)
		for _, row := range out {
			if row.Media == "series" && row.Subject == 700002 && row.Covered == 3 &&
				(row.State == "indexed" || row.State == "accessible" || row.State == "sampled_playable") {
				return true
			}
		}
		return false
	})
	var series acquire.SeriesDetail
	call("GET", "/series/700002", nil, http.StatusOK, &series)
	if len(series.Episodes) != 3 || series.AiredAvailable != 3 || series.Episodes[0].Asset == "" ||
		series.Episodes[0].Asset != series.Episodes[1].Asset || series.Episodes[2].Asset == series.Episodes[1].Asset {
		t.Fatalf("multi-episode association: %+v", series)
	}
	stop()

	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.adds) != 2 || w.adds[0] != "alpha-harbor-2021" || w.adds[1] != "alpha-coast-s01" {
		t.Fatalf("InfiniDysk submissions (no duplicates expected): %v", w.adds)
	}
	if w.gets != 2 {
		t.Fatalf("NZB downloads %d, want one per release", w.gets)
	}
	moviePath := filepath.Join(library, "movies", "Alpha Harbor (2021) {tmdb-700001}", "Alpha Harbor (2021) {tmdb-700001}.mp4")
	published := map[string]string{
		moviePath: "/media/movies/Alpha Harbor (2021) {tmdb-700001}/Alpha Harbor (2021) {tmdb-700001}.mp4",
		filepath.Join(library, "tv", "Alpha Coast [tmdb-700002]", "Season 01", "Alpha Coast - S01E01-E02.mp4"): "/media/tv/Alpha Coast [tmdb-700002]/Season 01/Alpha Coast - S01E01-E02.mp4",
		filepath.Join(library, "tv", "Alpha Coast [tmdb-700002]", "Season 01", "Alpha Coast - S01E03.mp4"):     "/media/tv/Alpha Coast [tmdb-700002]/Season 01/Alpha Coast - S01E03.mp4",
	}
	scanned := map[string]bool{}
	for _, s := range w.scans {
		scanned[s["path"]] = true
	}
	for local, remote := range published {
		info, err := os.Lstat(local)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			entries, _ := filepath.Glob(filepath.Join(library, "*", "*", "*"))
			t.Fatalf("published link %s: %v (library: %v)", local, err, entries)
		}
		target, _ := filepath.EvalSymlinks(local)
		if !strings.HasPrefix(target, w.content+string(filepath.Separator)) || strings.Contains(strings.ToLower(target), "sample") {
			t.Fatalf("%s resolves to %s", local, target)
		}
		media, err := mediaprobe.ProbeFile(local)
		if v, ok := media.Video(); err != nil || !ok || v.Codec != "avc1" || media.Seconds < 1.9 {
			t.Fatalf("published media probe %s: %+v %v", local, media, err)
		}
		if !scanned[remote] {
			t.Fatalf("Silo was not notified for %s; scans=%v", remote, w.scans)
		}
	}
	if len(w.scans) != len(published) {
		t.Fatalf("Silo notifications %d want %d: %v", len(w.scans), len(published), w.scans)
	}
	if info, _ := mediaprobe.ProbeFile(moviePath); info.Seconds < 3.9 {
		t.Fatalf("movie link must resolve to the feature, not the sample: %+v", info)
	}
	dsn := url.URL{Scheme: "file", Path: filepath.Join(data, "acquisition-live", "live.sqlite"), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var refs, assets int
	if err := db.QueryRow("SELECT (SELECT count(*) FROM release_refs),(SELECT count(*) FROM assets)").Scan(&refs, &assets); err != nil {
		t.Fatal(err)
	}
	if assets != 3 || refs < 2 {
		t.Fatalf("live ledger refs=%d assets=%d", refs, assets)
	}
	for _, f := range []string{"live.sqlite", "publications.sqlite"} {
		b, _ := os.ReadFile(filepath.Join(data, "acquisition-live", f))
		for _, secret := range []string{"nzb-key", "idk-key", "sa_alpha", "tmdb-token"} {
			if bytes.Contains(b, []byte(secret)) {
				t.Fatalf("%s persisted credential %q", f, secret)
			}
		}
	}
}

func TestOperatorLiveModeSelectionDoesNotGrabWhenSiloScanIsForbidden(t *testing.T) {
	w := &liveWorld{scanDenied: true, media: map[string][]string{
		"alpha-harbor-2021": {"Alpha.Harbor.2021.1080p.WEB-DL.H264.mp4"},
	}}
	h := newLiveHarness(t, w)
	h.call("POST", "/movies", map[string]any{
		"id": 700001, "profile": "alpha-hd", "monitored": true,
	}, http.StatusCreated, nil)
	var offers operatorflow.Offers
	h.call("GET", "/movies/700001/releases", nil, http.StatusOK, &offers)
	if len(offers.Ranked) != 1 {
		t.Fatalf("expected an eligible release during read-only preview: %+v", offers)
	}
	h.call("POST", "/movies/700001/releases/select", map[string]any{
		"candidate_id": offers.Ranked[0].ID, "confirm": true,
	}, http.StatusServiceUnavailable, nil)
	var pending []acquire.OperatorAcquisition
	h.call("GET", "/acquisitions", nil, http.StatusOK, &pending)
	if len(pending) != 0 {
		t.Fatalf("selection with a read-only Silo key must not queue an acquisition: %+v", pending)
	}
	h.stop()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.gets != 0 || len(w.adds) != 0 {
		t.Fatalf("read-only Silo key must not spend an indexer grab or provider submission: grabs=%d submits=%d", w.gets, len(w.adds))
	}
}

func TestOperatorLiveModeVirtualIndividualEpisode(t *testing.T) {
	const releaseID = "alpha-coast-s01e02"
	w := &liveWorld{materialize: true, media: map[string][]string{
		releaseID: {"Alpha.Coast.S01E02.1080p.mp4"},
	}}
	h := newLiveHarness(t, w)
	h.call("POST", "/series", map[string]any{"id": 700002, "profile": "alpha-hd",
		"monitoring": map[string]any{"mode": "episodes", "episode_ids": []int64{2}}}, http.StatusCreated, nil)
	h.call("POST", "/series/700002/search", nil, http.StatusAccepted, nil)
	h.wait("individual episode indexed", func() bool {
		var rows []acquire.OperatorAcquisition
		h.call("GET", "/acquisitions", nil, http.StatusOK, &rows)
		for _, row := range rows {
			if row.Media == "series" && row.Subject == 700002 && row.Covered == 1 &&
				(row.State == "indexed" || row.State == "accessible" || row.State == "sampled_playable") {
				return true
			}
		}
		return false
	})
	var series acquire.SeriesDetail
	h.call("GET", "/series/700002", nil, http.StatusOK, &series)
	if len(series.Episodes) != 3 || series.AiredAvailable != 1 || series.Episodes[0].Asset != "" ||
		series.Episodes[1].Asset == "" || series.Episodes[2].Asset != "" {
		t.Fatalf("individual release must cover only the selected episode: %+v", series)
	}
	h.stop()

	local := filepath.Join(h.library, "tv", "Alpha Coast [tmdb-700002]", "Season 01", "Alpha Coast - S01E02.mp4")
	info, err := os.Lstat(local)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("individual episode was not published as a symlink: %v", err)
	}
	probe, err := mediaprobe.ProbeFile(local)
	if err != nil || probe.Seconds < 1.9 || probe.Seconds > 2.1 {
		t.Fatalf("individual episode fixture duration: %+v, %v", probe, err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	want := "/media/tv/Alpha Coast [tmdb-700002]/Season 01/Alpha Coast - S01E02.mp4"
	if len(w.adds) != 1 || w.adds[0] != releaseID || w.nzbGets[releaseID] != 1 ||
		len(w.catalog) != 1 || w.catalog[want].fileID == "" {
		t.Fatalf("expected exactly one individual episode grab, submission and catalog hit: adds=%v gets=%v catalog=%v", w.adds, w.nzbGets, w.catalog)
	}
}

// TestOperatorLiveModeRecoversFromProviderFaults injects provider faults into
// the live pipeline: an indexer outage while fetching the NZB (nothing was
// sent), InfiniDysk's "download folder no longer exists" status, a lost Silo
// scan response, a definitive release failure followed by an alternative
// release, and an indexer authentication failure.
func TestOperatorLiveModeRecoversFromProviderFaults(t *testing.T) {
	w := &liveWorld{materialize: true,
		media: map[string][]string{
			"beta-harbor-2022": {"Beta.Harbor.2022.1080p.WEB-DL.H264.mp4"},
			"delta-field-web":  {"Delta.Field.2022.1080p.WEB-DL.H264.mp4"},
			"delta-field-bd":   {"Delta.Field.2022.1080p.BluRay.x264.mp4"},
		},
		movies: map[string][2]string{"700003": {"Beta Harbor", "2022-02-02"}, "700004": {"Gamma Ridge", "2023-03-03"},
			"700005": {"Delta Field", "2022-04-04"}},
		releases: map[string][][2]string{
			"700003": {{"Beta.Harbor.2022.1080p.WEB-DL.H264", "beta-harbor-2022"}},
			"700004": {{"Gamma.Ridge.2023.1080p.WEB-DL.H264", "gamma-ridge-2023"}},
			"700005": {{"Delta.Field.2022.1080p.WEB-DL.H264", "delta-field-web"}, {"Delta.Field.2022.1080p.BluRay.x264", "delta-field-bd"}},
		},
		getFailures: map[string]int{"beta-harbor-2022": 1},
		folderGone:  map[string]bool{"beta-harbor-2022": true},
		loseScans:   1,
		rejectFirst: "delta-field-",
		authFail:    map[string]bool{},
	}
	h := newLiveHarness(t, w)
	movie := func(id int) acquire.MovieSummary {
		var out acquire.MovieSummary
		h.call("GET", fmt.Sprintf("/movies/%d", id), nil, http.StatusOK, &out)
		return out
	}
	indexed := func(id int) func() bool {
		return func() bool {
			s := movie(id).JobState
			return s == "indexed" || s == "accessible" || s == "sampled_playable"
		}
	}
	h.call("POST", "/movies", map[string]any{"id": 700003, "profile": "alpha-hd", "monitored": true}, http.StatusCreated, nil)
	h.call("POST", "/movies/700003/search", nil, http.StatusAccepted, nil)
	h.wait("movie indexed after NZB outage, folder-gone status and lost scan", func() bool {
		return indexed(700003)()
	})

	h.call("POST", "/movies", map[string]any{"id": 700005, "profile": "alpha-hd", "monitored": true}, http.StatusCreated, nil)
	h.call("POST", "/movies/700005/search", nil, http.StatusAccepted, nil)
	h.wait("alternative release indexed after a definitive failure", indexed(700005))

	w.mu.Lock()
	w.authFail["700004"] = true
	w.mu.Unlock()
	h.call("POST", "/movies", map[string]any{"id": 700004, "profile": "alpha-hd", "monitored": true}, http.StatusCreated, nil)
	h.call("POST", "/movies/700004/search", nil, http.StatusAccepted, nil)
	h.wait("indexer authentication failure recorded", func() bool {
		var ix []struct {
			Key   string
			Stats struct {
				AuthenticationFailures int `json:"authentication_failures"`
			}
		}
		h.call("GET", "/indexers", nil, http.StatusOK, &ix)
		for _, x := range ix {
			if x.Key == "alpha-nzb" && x.Stats.AuthenticationFailures > 0 {
				return true
			}
		}
		return false
	})
	time.Sleep(300 * time.Millisecond)
	if s := movie(700004).JobState; s != "searching" && s != "requires_intervention" && s != "admitted" {
		t.Fatalf("an indexer authentication failure must not select or submit a release: %s", s)
	}
	h.stop()

	w.mu.Lock()
	defer w.mu.Unlock()
	count := map[string]int{}
	for _, r := range w.adds {
		count[r]++
	}
	if count["beta-harbor-2022"] != 1 || w.nzbGets["beta-harbor-2022"] != 2 {
		t.Fatalf("a not-sent submission must be retried once without a duplicate write: adds=%v gets=%v", w.adds, w.nzbGets)
	}
	if count["delta-field-web"]+count["delta-field-bd"] != 2 || count["delta-field-web"] > 1 || count["delta-field-bd"] > 1 {
		t.Fatalf("the failed release must be replaced by the alternative exactly once: %v", w.adds)
	}
	if count["gamma-ridge-2023"] != 0 {
		t.Fatalf("submitted despite indexer authentication failure: %v", w.adds)
	}
	beta := filepath.Join(h.library, "movies", "Beta Harbor (2022) {tmdb-700003}", "Beta Harbor (2022) {tmdb-700003}.mp4")
	if _, err := mediaprobe.ProbeFile(beta); err != nil {
		t.Fatalf("published movie after faults: %v", err)
	}
	delta, err := filepath.EvalSymlinks(filepath.Join(h.library, "movies", "Delta Field (2022) {tmdb-700005}", "Delta Field (2022) {tmdb-700005}.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	var winner string
	for _, j := range w.jobs {
		if j.id != w.rejected && strings.HasPrefix(j.release, "delta-field-") {
			winner = j.release
		}
	}
	if !strings.Contains(delta, string(filepath.Separator)+winner+string(filepath.Separator)) {
		t.Fatalf("published %s, want the alternative release %s", delta, winner)
	}
	if len(w.catalog) != 2 {
		t.Fatalf("lost scan must reconcile without duplicate catalog entries: %v", w.catalog)
	}
}
