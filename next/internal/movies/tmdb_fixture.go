package movies

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var (
	ErrMetadataAuth        = errors.New("metadata authentication failed")
	ErrMetadataMissing     = errors.New("movie metadata not found")
	ErrMetadataRateLimit   = errors.New("metadata provider rate limited")
	ErrMetadataUnavailable = errors.New("metadata provider unavailable")
)

// TMDBFixture implements the documented details + append_to_response shape
// only against an isolated literal-loopback HTTP fixture.
type TMDBFixture struct {
	endpoint url.URL
	token    string
	client   *http.Client
}

func NewTMDBFixture(base, token string) (*TMDBFixture, error) {
	u, err := url.Parse(base)
	if err != nil || u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(base, "#") || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("invalid TMDB fixture endpoint")
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil || ip.Zone() != "" || !ip.Unmap().IsLoopback() {
		return nil, errors.New("TMDB fixture requires a literal loopback endpoint")
	}
	if strings.TrimSpace(token) == "" || strings.ContainsAny(token, "\r\n") {
		return nil, ErrMetadataAuth
	}
	c := &http.Client{Timeout: 3 * time.Second,
		Transport:     &http.Transport{DisableKeepAlives: true}, // no environment proxy
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &TMDBFixture{endpoint: *u, token: token, client: c}, nil
}

func (*TMDBFixture) String() string   { return "TMDB fixture (authorization redacted)" }
func (*TMDBFixture) GoString() string { return "TMDB fixture (authorization redacted)" }

func (c *TMDBFixture) MovieDetails(ctx context.Context, id int64) (Metadata, error) {
	if !ValidTMDBID(id) {
		return Metadata{}, ErrInvalidMetadata
	}
	u := c.endpoint.JoinPath("3", "movie", strconv.FormatInt(id, 10))
	u.RawQuery = url.Values{"append_to_response": {"external_ids,alternative_titles"}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Metadata{}, ErrMetadataUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return Metadata{}, ErrMetadataUnavailable
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return Metadata{}, ErrMetadataAuth
	case http.StatusNotFound:
		return Metadata{}, ErrMetadataMissing
	case http.StatusTooManyRequests:
		return Metadata{}, ErrMetadataRateLimit
	case http.StatusOK:
	default:
		return Metadata{}, ErrMetadataUnavailable
	}
	const maxBody = 256 << 10
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(data) > maxBody {
		return Metadata{}, ErrInvalidMetadata
	}
	var row struct {
		ID          int64  `json:"id"`
		Title       string `json:"title"`
		Original    string `json:"original_title"`
		ReleaseDate string `json:"release_date"`
		PosterPath  string `json:"poster_path"`
		IMDbID      string `json:"imdb_id"`
		External    struct {
			IMDbID string `json:"imdb_id"`
		} `json:"external_ids"`
		Alternatives struct {
			Titles []struct {
				Title string `json:"title"`
			} `json:"titles"`
		} `json:"alternative_titles"`
	}
	if len(bytes.TrimSpace(data)) == 0 || json.Unmarshal(data, &row) != nil {
		return Metadata{}, ErrInvalidMetadata
	}
	if row.ID != id || (row.IMDbID != "" && row.External.IMDbID != "" && row.IMDbID != row.External.IMDbID) {
		return Metadata{}, ErrIdentityConflict
	}
	m := Metadata{TMDBID: row.ID, IMDbID: row.IMDbID, Title: row.Title, ReleaseDate: row.ReleaseDate, Poster: row.PosterPath}
	if m.IMDbID == "" {
		m.IMDbID = row.External.IMDbID
	}
	if strings.TrimSpace(row.Original) != "" {
		m.Aliases = append(m.Aliases, row.Original)
	}
	for _, v := range row.Alternatives.Titles {
		m.Aliases = append(m.Aliases, v.Title)
	}
	return m.Normalize()
}
