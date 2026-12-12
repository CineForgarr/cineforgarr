package feeds

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
)

// Simkl trending adapter, written against api.simkl.org/api-reference/
// trending: static JSON files on the data.simkl.in CDN at
// /discover/trending/{movies|tv}/{today|week|month}_100.json. They need no
// user token. Items carry ids.tmdb as a string; the media type comes from
// the file, never from the item. Simkl requires its name in the section
// title wherever this data is shown ("Simkl Trending").
type Simkl struct {
	base url.URL
	http *http.Client
}

const SimklEndpoint = "https://data.simkl.in"

// SimklAttribution is the label Simkl's terms require next to the data.
const SimklAttribution = "Simkl Trending"

func NewSimkl(endpoint string, httpClient *http.Client) (*Simkl, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("invalid Simkl endpoint")
	}
	if httpClient == nil {
		return nil, errors.New("an egress-bound HTTP client is required")
	}
	return &Simkl{base: *u, http: httpClient}, nil
}

// simklRow is the observed shape of the live trending files (checked
// 2026-12-09): no "year" field, "release_date" as MM/DD/YYYY, string IDs and
// per-site ratings. "year" is still read in case Simkl adds it.
type simklRow struct {
	Title       string   `json:"title"`
	Year        any      `json:"year"`
	ReleaseDate string   `json:"release_date"`
	Language    string   `json:"original_language"`
	Genres      []string `json:"genres"`
	Ratings     struct {
		Simkl simklRating `json:"simkl"`
		IMDb  simklRating `json:"imdb"`
	} `json:"ratings"`
	IDs struct {
		TMDB any    `json:"tmdb"`
		IMDb string `json:"imdb"`
	} `json:"ids"`
}

type simklRating struct {
	Rating float64 `json:"rating"`
	Votes  int     `json:"votes"`
}

// simklDate accepts MM/DD/YYYY (observed) and YYYY-MM-DD; it returns the
// ISO date and year, or zero values.
func simklDate(s string) (string, int) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{"01/02/2006", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil && t.Year() >= 1870 && t.Year() <= 2200 {
			return t.Format("2006-01-02"), t.Year()
		}
	}
	return "", 0
}

func looseInt(v any) int64 {
	switch x := v.(type) {
	case float64:
		if x == float64(int64(x)) {
			return int64(x)
		}
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		if err == nil {
			return n
		}
	}
	return 0
}

// simklGenres keeps only genres that are also TMDB genre names (the names
// discovery rules use), in TMDB's spelling, and drops the rest.
func simklGenres(in []string) []string {
	var out []string
	for _, g := range in {
		for _, name := range genreNames {
			if strings.EqualFold(name, strings.TrimSpace(g)) && !slices.Contains(out, name) && len(out) < 20 {
				out = append(out, name)
			}
		}
	}
	return out
}

// Trending reads one trending file. It is a single page of up to 100 titles.
func (s *Simkl) Trending(ctx context.Context, media discovery.Media, window string) ([]discovery.Candidate, error) {
	if window != "today" && window != "week" && window != "month" {
		return nil, errors.New("invalid Simkl trending window")
	}
	folder := "movies"
	if media == discovery.Series {
		folder = "tv"
	}
	u := s.base.JoinPath("discover", "trending", folder, window+"_100.json")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errors.New("could not build the Simkl request")
	}
	resp, err := s.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("Simkl could not be reached")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("Simkl returned status " + strconv.Itoa(resp.StatusCode))
	}
	const maxBody = 2 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	var rows []simklRow
	if err != nil || len(data) > maxBody || json.Unmarshal(data, &rows) != nil || len(rows) > 500 {
		return nil, errors.New("Simkl response did not match the documented shape")
	}
	out := make([]discovery.Candidate, 0, len(rows))
	for _, r := range rows {
		c := discovery.Candidate{Media: media, TMDBID: looseInt(r.IDs.TMDB), Title: strings.TrimSpace(r.Title), Year: int(looseInt(r.Year))}
		if date, year := simklDate(r.ReleaseDate); year != 0 {
			if c.Year == 0 {
				c.Year = year
			}
			if media == discovery.Movie {
				c.ReleaseDate = date
			}
		}
		// Prefer Simkl's own rating; fall back to the IMDb rating it reports.
		for _, rt := range []simklRating{r.Ratings.Simkl, r.Ratings.IMDb} {
			if rt.Rating > 0 && rt.Rating <= 10 && rt.Votes >= 0 {
				c.Rating, c.Votes = rt.Rating, rt.Votes
				break
			}
		}
		if l := strings.TrimSpace(r.Language); len(l) == 2 {
			c.Language = strings.ToLower(l)
		}
		c.Genres = simklGenres(r.Genres)
		if imdbID.MatchString(r.IDs.IMDb) {
			c.IMDbID = r.IDs.IMDb
		}
		out = append(out, c)
	}
	return out, nil
}
