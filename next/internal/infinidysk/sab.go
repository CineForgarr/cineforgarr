// Package infinidysk contains a bounded SAB-compatible client for InfiniDysk.
// A successful addfile response is only submission evidence, never proof that
// an asset is materialized, published, indexed, accessible or playable.
package infinidysk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type ErrorKind string

const (
	Auth           ErrorKind = "authentication"
	RateLimit      ErrorKind = "rate_limit"
	Outage         ErrorKind = "provider_outage"
	UncertainWrite ErrorKind = "uncertain_write"
	Rejected       ErrorKind = "individual_release"
	Contract       ErrorKind = "invalid_provider_evidence"
)

type Fault struct {
	Kind       ErrorKind
	RetryAfter time.Duration
}

func (f *Fault) Error() string { return string(f.Kind) }

type Options struct {
	Client           *http.Client
	Timeout          time.Duration
	MaxNZBBytes      int
	MaxResponseBytes int64
	MaxHistoryItems  int
	// AllowPlainHTTP admits a non-loopback http:// endpoint. Only the egress
	// policy sets it, for owner-marked private destinations.
	AllowPlainHTTP bool
}
type Client struct {
	endpoint    *url.URL
	apiKey      string
	http        *http.Client
	maxNZB      int
	maxResponse int64
	maxItems    int
}
type Receipt struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
}
type slot struct {
	ID       string `json:"nzo_id"`
	Filename string `json:"filename"`
	NZBName  string `json:"nzb_name"`
	Status   string `json:"status"`
	Category string `json:"category"`
	Storage  string `json:"storage"`
}

func New(endpoint, apiKey string, o Options) (*Client, error) {
	u, e := url.Parse(endpoint)
	if e != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || (u.Scheme != "https" && !(u.Scheme == "http" && (o.AllowPlainHTTP || loopback(u.Hostname())))) {
		return nil, &Fault{Kind: Contract}
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, errors.New("InfiniDysk API key is required")
	}
	if o.Timeout <= 0 {
		o.Timeout = 10 * time.Second
	}
	if o.MaxNZBBytes <= 0 {
		o.MaxNZBBytes = 8 << 20
	}
	if o.MaxNZBBytes > 32<<20 {
		return nil, errors.New("NZB limit exceeds 32 MiB safety ceiling")
	}
	if o.MaxResponseBytes <= 0 {
		o.MaxResponseBytes = 1 << 20
	}
	if o.MaxResponseBytes > 8<<20 {
		return nil, errors.New("response limit exceeds 8 MiB safety ceiling")
	}
	if o.MaxHistoryItems <= 0 {
		o.MaxHistoryItems = 100
	}
	if o.MaxHistoryItems > 500 {
		return nil, errors.New("history limit exceeds 500 safety ceiling")
	}
	h := o.Client
	if h == nil {
		h = &http.Client{}
	}
	hc := *h
	if hc.Timeout <= 0 {
		hc.Timeout = o.Timeout
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{endpoint: u, apiKey: apiKey, http: &hc, maxNZB: o.MaxNZBBytes, maxResponse: o.MaxResponseBytes, maxItems: o.MaxHistoryItems}, nil
}
func loopback(h string) bool {
	addr, err := netip.ParseAddr(h)
	return strings.EqualFold(h, "localhost") || (err == nil && addr.Unmap().IsLoopback())
}
func (c *Client) requestURL(q url.Values) string {
	u := *c.endpoint
	x := u.Query()
	for k, vs := range q {
		for _, v := range vs {
			x.Add(k, v)
		}
	}
	x.Set("apikey", c.apiKey)
	x.Set("output", "json")
	u.RawQuery = x.Encode()
	return u.String()
}
func (c *Client) do(req *http.Request) ([]byte, error) {
	resp, e := c.http.Do(req)
	if e != nil {
		return nil, &Fault{Kind: Outage}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		switch resp.StatusCode {
		case 401, 403:
			return nil, &Fault{Kind: Auth}
		case 429:
			return nil, &Fault{Kind: RateLimit, RetryAfter: retry(resp.Header.Get("Retry-After"))}
		default:
			if resp.StatusCode >= 500 {
				return nil, &Fault{Kind: Outage}
			}
			return nil, &Fault{Kind: Contract}
		}
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, c.maxResponse+1))
	if e != nil {
		return nil, &Fault{Kind: Outage}
	}
	if int64(len(b)) > c.maxResponse {
		return nil, &Fault{Kind: Contract}
	}
	return b, nil
}
func retry(v string) time.Duration {
	const maxDelay = 24 * time.Hour
	if n, e := strconv.ParseInt(strings.TrimSpace(v), 10, 64); e == nil && n >= 0 {
		return time.Duration(min(n, int64(maxDelay/time.Second))) * time.Second
	}
	if t, e := http.ParseTime(v); e == nil && t.After(time.Now()) {
		return min(time.Until(t), maxDelay)
	}
	return 0
}
func keyName(key string) (string, error) {
	if len(key) < 8 || len(key) > 80 {
		return "", errors.New("submission key length is invalid")
	}
	for _, r := range key {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return "", errors.New("submission key is not a safe filename token")
		}
	}
	return "cf-" + key + ".nzb", nil
}

// AddFile is the SAB-compatible multipart addfile call. Its returned nzo_id
// confirms acceptance only. It does not retry writes, even on transport error.
func (c *Client) AddFile(ctx context.Context, key string, nzb []byte) (Receipt, error) {
	return c.addFile(ctx, key, "", nzb)
}

func (c *Client) addFile(ctx context.Context, key, category string, nzb []byte) (Receipt, error) {
	filename, e := keyName(key)
	if e != nil {
		return Receipt{}, e
	}
	if len(nzb) == 0 || len(nzb) > c.maxNZB {
		return Receipt{}, &Fault{Kind: Contract}
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, e := mw.CreateFormFile("name", filename)
	if e != nil {
		return Receipt{}, e
	}
	if _, e = part.Write(nzb); e != nil {
		return Receipt{}, e
	}
	if e = mw.Close(); e != nil {
		return Receipt{}, e
	}
	params := url.Values{"mode": {"addfile"}}
	if category != "" {
		params.Set("cat", category)
	}
	u, _ := url.Parse(c.requestURL(params))
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), &body)
	if e != nil {
		return Receipt{}, e
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	resp, e := c.http.Do(req)
	if e != nil {
		return Receipt{}, &Fault{Kind: UncertainWrite}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		switch resp.StatusCode {
		case 401, 403:
			return Receipt{}, &Fault{Kind: Auth}
		case 429:
			return Receipt{}, &Fault{Kind: RateLimit, RetryAfter: retry(resp.Header.Get("Retry-After"))}
		case 422:
			return Receipt{}, &Fault{Kind: Rejected}
		default:
			if resp.StatusCode >= 500 {
				return Receipt{}, &Fault{Kind: UncertainWrite}
			}
			// Generic client errors may indicate API/configuration drift. Do not
			// incorrectly poison an individual release for a systemic contract fault.
			return Receipt{}, &Fault{Kind: Contract}
		}
	}
	data, e := io.ReadAll(io.LimitReader(resp.Body, c.maxResponse+1))
	if e != nil {
		return Receipt{}, &Fault{Kind: UncertainWrite}
	}
	if int64(len(data)) > c.maxResponse {
		return Receipt{}, &Fault{Kind: UncertainWrite}
	}
	var result struct {
		Status *bool    `json:"status"`
		IDs    []string `json:"nzo_ids"`
		Error  string   `json:"error"`
	}
	if json.Unmarshal(data, &result) != nil || result.Status == nil {
		return Receipt{}, &Fault{Kind: UncertainWrite}
	}
	if !*result.Status && len(result.IDs) == 0 && result.Error != "" {
		return Receipt{}, &Fault{Kind: Contract}
	}
	if !*result.Status || result.Error != "" || len(result.IDs) != 1 || strings.TrimSpace(result.IDs[0]) == "" {
		return Receipt{}, &Fault{Kind: UncertainWrite}
	}
	return Receipt{ID: result.IDs[0], Filename: filename}, nil
}

func (c *Client) page(ctx context.Context, mode, nameStem string) ([]slot, error) {
	params := url.Values{"mode": {mode}, "start": {"0"}, "limit": {strconv.Itoa(c.maxItems)}, "search": {nameStem}}
	if mode == "history" {
		// InfiniDysk's history handler ignores limit in favor of pageSize.
		params.Set("pageSize", strconv.Itoa(c.maxItems))
	}
	u, _ := url.Parse(c.requestURL(params))
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if e != nil {
		return nil, e
	}
	req.Header.Set("Accept", "application/json")
	data, e := c.do(req)
	if e != nil {
		return nil, e
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(data, &envelope) != nil {
		return nil, &Fault{Kind: Contract}
	}
	raw, ok := envelope[mode]
	if !ok {
		return nil, &Fault{Kind: Contract}
	}
	var page struct {
		Slots *[]slot `json:"slots"`
		Total *int    `json:"noofslots"`
	}
	if json.Unmarshal(raw, &page) != nil || page.Slots == nil || len(*page.Slots) > c.maxItems {
		return nil, &Fault{Kind: Contract}
	}
	if page.Total != nil && len(*page.Slots) != *page.Total {
		// A partial/inconsistent correlation view cannot establish uniqueness.
		return nil, &Fault{Kind: Contract}
	}
	if page.Total == nil && len(*page.Slots) == c.maxItems {
		return nil, &Fault{Kind: Contract}
	}
	return *page.Slots, nil
}

// Find scans one bounded current queue page and one bounded history page. Only
// exact generated filenames with a stable backend nzo_id are considered. A
// repeated filename with different IDs is ambiguous and is returned as two
// matches so the lifecycle owner can stop for intervention.
func (c *Client) Find(ctx context.Context, key string) ([]Receipt, error) {
	filename, e := keyName(key)
	if e != nil {
		return nil, e
	}
	stem := strings.TrimSuffix(filename, ".nzb")
	seen := map[string]bool{}
	var out []Receipt
	for _, mode := range []string{"queue", "history"} {
		x, err := c.page(ctx, mode, stem)
		if err != nil {
			return nil, err
		}
		for _, s := range x {
			match := s.Filename == filename || (mode == "queue" && s.Filename == stem)
			if mode == "history" && s.NZBName != "" {
				match = s.NZBName == filename
			}
			if !match || seen[s.ID] {
				continue
			}
			if strings.TrimSpace(s.ID) == "" {
				return nil, &Fault{Kind: Contract}
			}
			seen[s.ID] = true
			out = append(out, Receipt{ID: s.ID, Filename: filename})
		}
	}
	return out, nil
}

func (c *Client) EndpointDescription() string {
	return "SAB-compatible endpoint (credentials redacted)"
}
func (c *Client) String() string {
	return fmt.Sprintf("InfiniDysk %s", c.EndpointDescription())
}
func (c *Client) GoString() string { return c.String() }
