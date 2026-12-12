// Package newznab implements a bounded, capability-first Newznab reader.
// It does not submit to indexers and never logs credential-bearing URLs.
package newznab

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ErrorKind string

const (
	ErrAuth        ErrorKind = "authentication"
	ErrRate        ErrorKind = "rate_limit"
	ErrOutage      ErrorKind = "provider_outage"
	ErrMalformed   ErrorKind = "malformed_response"
	ErrUnsafeURL   ErrorKind = "unsafe_url"
	ErrUnsupported ErrorKind = "unsupported_capability"
	// ErrReleaseGone means the indexer no longer has this one item (Newznab
	// error 300, or 404 for a download). It is a release-level failure:
	// retrying cannot help, and it says nothing about the indexer's health.
	ErrReleaseGone ErrorKind = "release_unavailable"
)

type Fault struct {
	Kind       ErrorKind
	RetryAfter time.Duration
}

func (f *Fault) Error() string { return string(f.Kind) }

type Options struct {
	Client       *http.Client
	Timeout      time.Duration
	MaxBodyBytes int64
	MaxResults   int
	MinInterval  time.Duration
	UserAgent    string
	// Use a stable non-secret configuration identifier per indexer. A
	// configured ledger charges caps and search requests against the same quota.
	IndexerKey string
	DailyLimit int
	Ledger     RequestLedger
	// Optional cooldown overrides; zero keeps the defaults (5 min auth,
	// 1 min rate limit without Retry-After).
	AuthCooldown, RateCooldown time.Duration
	// AllowPlainHTTP admits an http:// endpoint other than loopback. Only the
	// egress policy sets it, for owner-marked private destinations.
	AllowPlainHTTP bool
	// KnownCapabilities, when set, is a recent probe recorded by the
	// operator; searches use it instead of requesting t=caps every time.
	KnownCapabilities *Capabilities
}

// ResultLedger optionally records how many results a successful search
// returned. It never receives titles, URLs or credentials.
type ResultLedger interface {
	RecordIndexerResults(ctx context.Context, id int64, count int) error
}

type RequestLedger interface {
	ReserveIndexerRequest(ctx context.Context, key, mode string, limit int, now time.Time) (int64, time.Duration, error)
	CompleteIndexerRequest(ctx context.Context, id int64, outcome string, cooldown time.Duration, now time.Time) error
}

type Client struct {
	endpoint   *url.URL
	apiKey     string
	http       *http.Client
	maxBody    int64
	maxResults int
	interval   time.Duration
	userAgent  string
	indexerKey string
	dailyLimit int
	ledger     RequestLedger
	authCool   time.Duration
	plain      bool
	known      *Capabilities
	rateCool   time.Duration
	mu         sync.Mutex
	next       time.Time
}
type Capabilities struct {
	MovieSearch     bool
	SupportedParams []string
	TVSearch        bool
	TVParams        []string
	Categories      []string
	MaxResults      int
}
type Result struct {
	ID, Title string
	// DownloadURL may contain provider credentials or a signed token. Treat it
	// as transient sensitive data; never log or persist it outside a vault.
	DownloadURL string `json:"-"`
	// FetchID is the indexer's plain release identifier for t=get, present
	// only when it is a short token that cannot carry a credential.
	FetchID    string
	SizeBytes  int64
	Attributes map[string]string
}
type SearchRequest struct {
	IDType, ID, Category string
	// FallbackIMDb is the title's IMDb ID (tt-prefixed or digits). A
	// tmdbid search uses it on an indexer that advertises imdbid but not
	// tmdbid (NZBGeek, for example).
	FallbackIMDb    string
	Title           string
	Limit, Offset   int
	Season, Episode *int
}
type Page struct {
	Results []Result
	// NextOffset is -1 when there is no advertised next page.
	NextOffset int
}

func New(endpoint, apiKey string, o Options) (*Client, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && (o.AllowPlainHTTP || isLoopbackHost(u.Hostname())))) {
		return nil, &Fault{Kind: ErrUnsafeURL}
	}
	if u.RawQuery != "" {
		return nil, errors.New("indexer endpoint must not contain query parameters")
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, errors.New("indexer API key is required")
	}
	if o.Timeout <= 0 {
		o.Timeout = 10 * time.Second
	}
	if o.MaxBodyBytes <= 0 {
		o.MaxBodyBytes = 2 << 20
	}
	if o.MaxBodyBytes > 16<<20 {
		return nil, errors.New("response limit exceeds 16 MiB safety ceiling")
	}
	if o.MaxResults <= 0 {
		o.MaxResults = 100
	}
	if o.MaxResults > 500 {
		return nil, errors.New("result limit exceeds 500 safety ceiling")
	}
	if o.MinInterval < 0 {
		return nil, errors.New("negative request interval")
	}
	if (o.Ledger == nil && (o.IndexerKey != "" || o.DailyLimit != 0)) ||
		(o.Ledger != nil && (strings.TrimSpace(o.IndexerKey) == "" || o.DailyLimit < 1 || o.DailyLimit > 10_000)) {
		return nil, errors.New("request ledger, indexer key and valid daily limit must be configured together")
	}
	if o.UserAgent == "" {
		o.UserAgent = "Cineforgarr/0.x (+local automation)"
	}
	h := o.Client
	if h == nil {
		h = &http.Client{}
	}
	// Do not permit redirects to leak the query-string credential to another host.
	hc := *h
	if hc.Timeout <= 0 {
		hc.Timeout = o.Timeout
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{endpoint: u, apiKey: apiKey, http: &hc, maxBody: o.MaxBodyBytes, maxResults: o.MaxResults, interval: o.MinInterval, userAgent: o.UserAgent,
		indexerKey: o.IndexerKey, dailyLimit: o.DailyLimit, ledger: o.Ledger,
		authCool: o.AuthCooldown, rateCool: o.RateCooldown, plain: o.AllowPlainHTTP, known: o.KnownCapabilities}, nil
}

func isLoopbackHost(h string) bool {
	addr, err := netip.ParseAddr(h)
	return strings.EqualFold(h, "localhost") || (err == nil && addr.Unmap().IsLoopback())
}
func (c *Client) wait(ctx context.Context) error {
	c.mu.Lock()
	now := time.Now()
	slot := c.next
	if slot.Before(now) {
		slot = now
	}
	d := slot.Sub(now)
	c.next = slot.Add(c.interval)
	c.mu.Unlock()
	if d == 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
func (c *Client) get(ctx context.Context, params url.Values, dst any) (err error) {
	if err := c.wait(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.ledger != nil {
		id, wait, reserveErr := c.ledger.ReserveIndexerRequest(ctx, c.indexerKey, params.Get("t"), c.dailyLimit, time.Now())
		if reserveErr != nil {
			return &Fault{Kind: ErrOutage}
		}
		if wait > 0 {
			return &Fault{Kind: ErrRate, RetryAfter: wait}
		}
		if id <= 0 {
			return &Fault{Kind: ErrOutage}
		}
		defer func() {
			outcome, cooldown := diagnostic(err)
			var f *Fault
			if errors.As(err, &f) {
				switch {
				case f.Kind == ErrAuth && c.authCool > 0:
					cooldown = c.authCool
				case f.Kind == ErrRate && f.RetryAfter == 0 && c.rateCool > 0:
					cooldown = c.rateCool
				}
			}
			finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			if e := c.ledger.CompleteIndexerRequest(finish, id, outcome, cooldown, time.Now()); e != nil {
				err = &Fault{Kind: ErrOutage}
			}
			if rl, ok := c.ledger.(ResultLedger); ok && err == nil {
				if feed, ok := dst.(*rss); ok && feed.Channel != nil {
					_ = rl.RecordIndexerResults(finish, id, len(feed.Channel.Items))
				}
			}
		}()
	}
	u := *c.endpoint
	q := u.Query()
	for k, v := range params {
		for _, x := range v {
			q.Add(k, x)
		}
	}
	q.Set("apikey", c.apiKey)
	q.Set("o", "xml")
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return &Fault{Kind: ErrUnsafeURL}
	}
	req.Header.Set("Accept", "application/xml, text/xml;q=0.9")
	req.Header.Set("User-Agent", c.userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &Fault{Kind: ErrOutage}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		switch resp.StatusCode {
		case 404:
			if params.Get("t") == "get" {
				return &Fault{Kind: ErrReleaseGone}
			}
			return &Fault{Kind: ErrMalformed}
		case 401, 403:
			return &Fault{Kind: ErrAuth}
		case 429:
			return &Fault{Kind: ErrRate, RetryAfter: retryAfter(resp.Header.Get("Retry-After"), time.Now())}
		default:
			if resp.StatusCode >= 500 {
				return &Fault{Kind: ErrOutage}
			}
			return &Fault{Kind: ErrMalformed}
		}
	}
	limit := c.maxBody
	doc, isNZB := dst.(*nzbDocument)
	if isNZB {
		limit = doc.limit
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return &Fault{Kind: ErrOutage}
	}
	if int64(len(body)) > limit {
		return &Fault{Kind: ErrMalformed}
	}
	var envelope struct {
		XMLName xml.Name
		Code    int `xml:"code,attr"`
	}
	if err := xml.Unmarshal(body, &envelope); err != nil {
		return &Fault{Kind: ErrMalformed}
	}
	if envelope.XMLName.Local == "error" {
		// Newznab API error codes. 1xx: account; 2xx: request; 300: item;
		// 5xx: request or download limit reached; 9xx: server side.
		switch envelope.Code {
		case 100, 101, 102:
			return &Fault{Kind: ErrAuth}
		case 202, 203, 910:
			return &Fault{Kind: ErrUnsupported}
		case 300:
			if params.Get("t") == "get" {
				return &Fault{Kind: ErrReleaseGone}
			}
			return &Fault{Kind: ErrMalformed}
		case 500, 501:
			return &Fault{Kind: ErrRate}
		case 900:
			return &Fault{Kind: ErrOutage}
		default:
			return &Fault{Kind: ErrMalformed}
		}
	}
	if isNZB {
		if envelope.XMLName.Local != "nzb" {
			return &Fault{Kind: ErrMalformed}
		}
		doc.body = body
		return nil
	}
	if err := xml.Unmarshal(body, dst); err != nil {
		return &Fault{Kind: ErrMalformed}
	}
	return nil
}

type nzbDocument struct {
	limit int64
	body  []byte
}

var safeFetchID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// fetchID prefers the newznab guid attribute, then a bare GUID, then the last
// path segment of a query-free GUID URL. Anything else is not fetchable.
func fetchID(guid, attr string) string {
	if v := strings.TrimSpace(attr); safeFetchID.MatchString(v) {
		return v
	}
	guid = strings.TrimSpace(guid)
	if safeFetchID.MatchString(guid) {
		return guid
	}
	if u, err := url.Parse(guid); err == nil && u.RawQuery == "" && u.User == nil && u.Fragment == "" && (u.Scheme == "https" || u.Scheme == "http") {
		if seg := u.Path[strings.LastIndex(u.Path, "/")+1:]; safeFetchID.MatchString(seg) {
			return seg
		}
	}
	return ""
}

// FetchNZB downloads one NZB with the Newznab t=get operation. It is charged
// to the same request ledger and cooldowns as searches (mode "get"), never
// follows redirects and accepts only an <nzb> document within maxBytes.
func (c *Client) FetchNZB(ctx context.Context, id string, maxBytes int64) ([]byte, error) {
	if !safeFetchID.MatchString(id) {
		return nil, errors.New("invalid release identifier")
	}
	if maxBytes <= 0 || maxBytes > 32<<20 {
		return nil, errors.New("NZB size limit must be within 32 MiB")
	}
	doc := &nzbDocument{limit: maxBytes}
	if err := c.get(ctx, url.Values{"t": {"get"}, "id": {id}}, doc); err != nil {
		return nil, err
	}
	return doc.body, nil
}

func diagnostic(err error) (string, time.Duration) {
	if err == nil {
		return "ok", 0
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "canceled", 0
	}
	var f *Fault
	if errors.As(err, &f) {
		switch f.Kind {
		case ErrRate:
			if f.RetryAfter > 0 {
				return string(f.Kind), f.RetryAfter
			}
			return string(f.Kind), time.Minute
		case ErrOutage:
			return string(f.Kind), 30 * time.Second
		case ErrAuth:
			return string(f.Kind), 5 * time.Minute
		default:
			return string(f.Kind), 0
		}
	}
	return string(ErrOutage), 30 * time.Second
}
func retryAfter(s string, now time.Time) time.Duration {
	const maxDelay = 24 * time.Hour
	if n, e := strconv.ParseInt(strings.TrimSpace(s), 10, 64); e == nil && n >= 0 {
		return time.Duration(min(n, int64(maxDelay/time.Second))) * time.Second
	}
	if t, e := http.ParseTime(s); e == nil && t.After(now) {
		return min(t.Sub(now), maxDelay)
	}
	return 0
}

type searchCaps struct {
	Available string `xml:"available,attr"`
	Params    string `xml:"supportedParams,attr"`
}

type capsXML struct {
	XMLName xml.Name `xml:"caps"`
	Limits  struct {
		Max int `xml:"max,attr"`
	} `xml:"limits"`
	Searching struct {
		Movie searchCaps `xml:"movie-search"`
		TV    searchCaps `xml:"tv-search"`
	} `xml:"searching"`
	Categories struct {
		Items []struct {
			ID      string `xml:"id,attr"`
			Subcats []struct {
				ID string `xml:"id,attr"`
			} `xml:"subcat"`
		} `xml:"category"`
	} `xml:"categories"`
}

func (c *Client) Capabilities(ctx context.Context) (Capabilities, error) {
	var raw capsXML
	if err := c.get(ctx, url.Values{"t": {"caps"}}, &raw); err != nil {
		return Capabilities{}, err
	}
	split := func(s string) []string {
		return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
	}
	if raw.Limits.Max < 0 {
		return Capabilities{}, &Fault{Kind: ErrMalformed}
	}
	out := Capabilities{
		MovieSearch: strings.EqualFold(raw.Searching.Movie.Available, "yes"), SupportedParams: split(raw.Searching.Movie.Params),
		TVSearch: strings.EqualFold(raw.Searching.TV.Available, "yes"), TVParams: split(raw.Searching.TV.Params),
		MaxResults: raw.Limits.Max,
	}
	seen := map[string]bool{}
	add := func(id string) {
		if id != "" && !seen[id] {
			out.Categories = append(out.Categories, id)
			seen[id] = true
		}
	}
	for _, v := range raw.Categories.Items {
		add(v.ID)
		for _, sub := range v.Subcats {
			add(sub.ID)
		}
	}
	return out, nil
}

type rss struct {
	XMLName xml.Name `xml:"rss"`
	Channel *struct {
		Items    []item `xml:"item"`
		Response *struct {
			Offset *int `xml:"offset,attr"`
			Total  *int `xml:"total,attr"`
		} `xml:"response"`
	} `xml:"channel"`
}
type item struct {
	Title     string `xml:"title"`
	GUID      string `xml:"guid"`
	Enclosure struct {
		URL    string `xml:"url,attr"`
		Length string `xml:"length,attr"`
	} `xml:"enclosure"`
	Attrs []struct {
		Name  string `xml:"name,attr"`
		Value string `xml:"value,attr"`
	} `xml:"attr"`
}

func (c *Client) Search(ctx context.Context, r SearchRequest) ([]Result, error) {
	p, err := c.searchPage(ctx, "movie", r)
	return p.Results, err
}

func searchKeys(mode string, r SearchRequest) ([]string, error) {
	if r.Offset < 0 || r.Offset > 100_000 || r.Limit < 0 {
		return nil, errors.New("invalid page bounds")
	}
	var keys []string
	if r.Title != "" {
		if len(r.Title) > 250 || strings.TrimSpace(r.Title) == "" || r.ID != "" || r.IDType != "" {
			return nil, errors.New("search requires one bounded title or external ID")
		}
		keys = append(keys, "q")
	} else {
		ok := r.IDType == "imdbid" || r.IDType == "tmdbid" || (mode == "tvsearch" && (r.IDType == "tvdbid" || r.IDType == "tvmazeid"))
		if !ok || !decimalID(r.IDType, r.ID) {
			return nil, errors.New("invalid external media ID")
		}
		keys = append(keys, r.IDType)
	}
	if r.Season != nil {
		if mode != "tvsearch" || *r.Season < 0 || *r.Season > 999 {
			return nil, errors.New("invalid season")
		}
		keys = append(keys, "season")
	}
	if r.Episode != nil {
		if r.Season == nil || *r.Episode < 0 || *r.Episode > 9999 {
			return nil, errors.New("invalid episode")
		}
		keys = append(keys, "ep")
	}
	if len(r.Category) > 64 || strings.IndexFunc(r.Category, func(ch rune) bool { return (ch < '0' || ch > '9') && ch != ',' }) >= 0 {
		return nil, errors.New("invalid category")
	}
	return keys, nil
}

func decimalID(kind, id string) bool {
	if len(id) > 32 {
		return false
	}
	if kind == "imdbid" && strings.HasPrefix(strings.ToLower(id), "tt") {
		id = id[2:]
	}
	return strings.Trim(id, "0") != "" && strings.IndexFunc(id, func(ch rune) bool { return ch < '0' || ch > '9' }) < 0
}

func (c *Client) searchPage(ctx context.Context, mode string, r SearchRequest) (Page, error) {
	if _, err := searchKeys(mode, r); err != nil {
		return Page{}, err
	}
	limit := r.Limit
	if limit <= 0 || limit > c.maxResults {
		limit = c.maxResults
	}
	params := url.Values{"t": {mode}, "limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(r.Offset)}}
	if r.Title != "" {
		params.Set("q", strings.TrimSpace(r.Title))
	} else {
		params.Set(r.IDType, r.ID)
	}
	if r.Season != nil {
		params.Set("season", strconv.Itoa(*r.Season))
	}
	if r.Episode != nil {
		params.Set("ep", strconv.Itoa(*r.Episode))
	}
	if r.Category != "" {
		params.Set("cat", r.Category)
	}
	return c.fetchPage(ctx, params, r.Offset, limit)
}

// RecentPage reads the newest items of the movie ("movie") or TV
// ("tvsearch") feed without a query or external ID: the indexer's RSS view.
// Results carry the same validation, URL safety and opaque IDs as searches.
// It requires the indexer to advertise that search mode.
func (c *Client) RecentPage(ctx context.Context, mode, category string, limit int) (Page, error) {
	if mode != "movie" && mode != "tvsearch" {
		return Page{}, errors.New("recent feed mode must be movie or tvsearch")
	}
	if _, err := searchKeys(mode, SearchRequest{IDType: "tmdbid", ID: "1", Category: category, Limit: limit}); err != nil {
		return Page{}, err
	}
	var caps Capabilities
	var err error
	if c.known != nil {
		caps = *c.known
	} else if caps, err = c.Capabilities(ctx); err != nil {
		return Page{}, err
	}
	if (mode == "movie" && !caps.MovieSearch) || (mode == "tvsearch" && !caps.TVSearch) {
		return Page{}, &Fault{Kind: ErrUnsupported}
	}
	if limit <= 0 || limit > c.maxResults {
		limit = c.maxResults
	}
	if caps.MaxResults > 0 && limit > caps.MaxResults {
		limit = caps.MaxResults
	}
	params := url.Values{"t": {mode}, "limit": {strconv.Itoa(limit)}, "offset": {"0"}}
	if category != "" {
		params.Set("cat", category)
	}
	return c.fetchPage(ctx, params, 0, limit)
}

func (c *Client) fetchPage(ctx context.Context, params url.Values, offset, limit int) (Page, error) {
	var raw rss
	if err := c.get(ctx, params, &raw); err != nil {
		return Page{}, err
	}
	if raw.Channel == nil || len(raw.Channel.Items) > limit {
		return Page{}, &Fault{Kind: ErrMalformed}
	}
	next := -1
	if meta := raw.Channel.Response; meta != nil {
		count := len(raw.Channel.Items)
		if meta.Offset == nil || meta.Total == nil || *meta.Offset != offset || *meta.Total < 0 || (count > 0 && *meta.Total < offset+count) || (count == 0 && offset < *meta.Total) {
			return Page{}, &Fault{Kind: ErrMalformed}
		}
		if count > 0 && offset+count < *meta.Total && offset+count <= 100_000 {
			next = offset + count
		}
	}
	out := make([]Result, 0, len(raw.Channel.Items))
	seen := map[string]int{}
	for _, it := range raw.Channel.Items {
		if strings.TrimSpace(it.Title) == "" {
			continue
		}
		u, e := url.Parse(it.Enclosure.URL)
		if e != nil || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && (c.plain || isLoopbackHost(u.Hostname())))) || u.Hostname() == "" {
			return Page{}, &Fault{Kind: ErrUnsafeURL}
		}
		size := int64(0)
		if it.Enclosure.Length != "" {
			size, e = strconv.ParseInt(it.Enclosure.Length, 10, 64)
			if e != nil || size < 0 {
				return Page{}, &Fault{Kind: ErrMalformed}
			}
		}
		// Provider GUIDs and enclosure URLs can contain API keys or signed
		// download tokens. Persist only an opaque deterministic fingerprint.
		identity := "guid:" + strings.TrimSpace(it.GUID)
		if strings.TrimSpace(it.GUID) == "" {
			identity = "url:" + it.Enclosure.URL
		}
		h := sha256.Sum256([]byte(c.endpoint.String() + "\x00" + identity))
		id := "sha256:" + hex.EncodeToString(h[:])
		attrs := map[string]string{}
		for _, a := range it.Attrs {
			if len(a.Name) > 64 || len(a.Value) > 256 {
				return Page{}, &Fault{Kind: ErrMalformed}
			}
			name := a.Name
			if key := identityAttribute(name); key != "" {
				name = key
				if previous, ok := attrs[name]; ok && previous != a.Value {
					return Page{}, &Fault{Kind: ErrMalformed}
				}
			}
			attrs[name] = a.Value
		}
		row := Result{ID: id, Title: strings.TrimSpace(it.Title), DownloadURL: it.Enclosure.URL, FetchID: fetchID(it.GUID, attrs["guid"]),
			SizeBytes: size, Attributes: attrs}
		if i, ok := seen[id]; ok {
			old := &out[i]
			previous, _ := url.Parse(old.DownloadURL) // validated above when first seen
			if old.Title != row.Title || (old.SizeBytes != 0 && row.SizeBytes != 0 && old.SizeBytes != row.SizeBytes) ||
				old.FetchID != row.FetchID || previous.Scheme != u.Scheme || previous.Host != u.Host || previous.EscapedPath() != u.EscapedPath() {
				return Page{}, &Fault{Kind: ErrMalformed}
			}
			// Same GUID and enclosure path may repeat with a rotated
			// signature or fewer attributes. Don't discard identity
			// evidence if it arrives on the second copy.
			for key, value := range row.Attributes {
				if identityAttribute(key) == "" || strings.TrimSpace(value) == "" {
					continue
				}
				if prior := old.Attributes[key]; strings.TrimSpace(prior) != "" && prior != value {
					return Page{}, &Fault{Kind: ErrMalformed}
				}
				old.Attributes[key] = value
			}
			if old.SizeBytes == 0 {
				old.SizeBytes = row.SizeBytes
			}
			continue
		}
		seen[id] = len(out)
		out = append(out, row)
	}
	return Page{Results: out, NextOffset: next}, nil
}

func identityAttribute(name string) string {
	name = strings.ToLower(name)
	switch name {
	case "imdb", "imdbid", "tmdb", "tmdbid", "tvdb", "tvdbid", "guid":
		return name
	}
	return ""
}

// SearchMovie requires fresh capability confirmation before issuing movie
// search traffic. Call Search only when a caller deliberately reuses a
// separately cached capability response with its own freshness policy.
func (c *Client) SearchMovie(ctx context.Context, r SearchRequest) ([]Result, error) {
	page, err := c.SearchMoviePage(ctx, r)
	return page.Results, err
}

func (c *Client) SearchMoviePage(ctx context.Context, r SearchRequest) (Page, error) {
	return c.capabilitySearch(ctx, "movie", r)
}

func (c *Client) SearchTVPage(ctx context.Context, r SearchRequest) (Page, error) {
	return c.capabilitySearch(ctx, "tvsearch", r)
}

func (c *Client) capabilitySearch(ctx context.Context, mode string, r SearchRequest) (Page, error) {
	if _, err := searchKeys(mode, r); err != nil {
		return Page{}, err
	}
	var caps Capabilities
	var err error
	if c.known != nil {
		caps = *c.known
	} else if caps, err = c.Capabilities(ctx); err != nil {
		return Page{}, err
	}
	available, params := caps.MovieSearch, caps.SupportedParams
	if mode == "tvsearch" {
		available, params = caps.TVSearch, caps.TVParams
	}
	if r.IDType == "tmdbid" && !supportsParam(params, "tmdbid") && supportsParam(params, "imdbid") && decimalID("imdbid", r.FallbackIMDb) {
		// Newznab's imdbid parameter is the numeric part without "tt".
		r.IDType, r.ID = "imdbid", strings.TrimPrefix(strings.ToLower(r.FallbackIMDb), "tt")
	}
	keys, err := searchKeys(mode, r)
	if err != nil {
		return Page{}, err
	}
	if !available {
		return Page{}, &Fault{Kind: ErrUnsupported}
	}
	for _, key := range keys {
		if !supportsParam(params, key) {
			return Page{}, &Fault{Kind: ErrUnsupported}
		}
	}
	if caps.MaxResults > 0 && (r.Limit == 0 || r.Limit > caps.MaxResults) {
		r.Limit = caps.MaxResults
	}
	return c.searchPage(ctx, mode, r)
}

func (c Capabilities) SupportsParam(p string) bool {
	return supportsParam(c.SupportedParams, p)
}

func supportsParam(params []string, p string) bool {
	for _, v := range params {
		if strings.EqualFold(v, p) {
			return true
		}
	}
	return false
}
func (r Result) String() string    { return fmt.Sprintf("%q (%d bytes)", r.Title, r.SizeBytes) }
func (r Result) GoString() string  { return r.String() }
func (c *Client) String() string   { return "Newznab client (credentials redacted)" }
func (c *Client) GoString() string { return c.String() }
