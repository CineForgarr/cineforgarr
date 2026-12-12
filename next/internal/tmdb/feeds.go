package tmdb

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Feed endpoints, written against the TMDB v3 reference
// (developer.themoviedb.org/reference): /3/trending/{movie|tv}/{day|week},
// /3/movie/{popular|top_rated|upcoming|now_playing},
// /3/tv/{popular|top_rated|airing_today|on_the_air}, /3/discover/{movie|tv},
// /3/list/{list_id} and /3/watch/providers/{movie|tv}. Only these paths and
// the parameters below are sent; nothing else is accepted from callers.

// FeedItem is one title from a TMDB list-style response.
type FeedItem struct {
	Media      string // "movie" or "tv"
	ID         int64
	Title      string
	Date       string
	Rating     float64
	Votes      int
	Popularity float64
	GenreIDs   []int
	Language   string
	Poster     string
}

// FeedPage is one page of a feed. TotalPages is 0 when the endpoint does
// not report pagination; callers then stop after the first page.
type FeedPage struct {
	Items      []FeedItem
	Page       int
	TotalPages int
}

type feedRow struct {
	ID         int64   `json:"id"`
	MediaType  string  `json:"media_type"`
	Title      string  `json:"title"`
	Name       string  `json:"name"`
	Release    string  `json:"release_date"`
	First      string  `json:"first_air_date"`
	Vote       float64 `json:"vote_average"`
	Votes      int     `json:"vote_count"`
	Popularity float64 `json:"popularity"`
	Genres     []int   `json:"genre_ids"`
	Language   string  `json:"original_language"`
	Poster     string  `json:"poster_path"`
	Adult      bool    `json:"adult"`
}

func (r feedRow) item(media string) (FeedItem, bool) {
	if r.MediaType != "" {
		media = r.MediaType
	}
	if media != "movie" && media != "tv" || !validID(r.ID) || r.Adult {
		return FeedItem{}, false
	}
	title, date := r.Title, r.Release
	if media == "tv" {
		title, date = r.Name, r.First
	}
	title = strings.TrimSpace(title)
	if title == "" || len(title) > 300 || r.Vote < 0 || r.Vote > 10 || r.Votes < 0 || len(r.Genres) > 20 {
		return FeedItem{}, false
	}
	if len(r.Language) > 8 {
		r.Language = ""
	}
	return FeedItem{Media: media, ID: r.ID, Title: title, Date: date, Rating: r.Vote, Votes: r.Votes,
		Popularity: r.Popularity, GenreIDs: r.Genres, Language: r.Language, Poster: r.Poster}, true
}

type pagedFeed struct {
	Page       int       `json:"page"`
	TotalPages int       `json:"total_pages"`
	Results    []feedRow `json:"results"`
}

// maxFeedPage bounds how deep any feed is read.
const maxFeedPage = 25

func (c *Client) paged(ctx context.Context, media string, q url.Values, page int, parts ...string) (FeedPage, error) {
	if page < 1 || page > maxFeedPage {
		return FeedPage{}, errors.New("feed page out of range")
	}
	if q == nil {
		q = url.Values{}
	}
	q.Set("page", strconv.Itoa(page))
	var raw pagedFeed
	if err := c.get(ctx, q, &raw, parts...); err != nil {
		return FeedPage{}, err
	}
	if raw.Page != page || raw.TotalPages < 0 || len(raw.Results) > 100 {
		return FeedPage{}, ErrContract
	}
	out := FeedPage{Page: raw.Page, TotalPages: min(raw.TotalPages, maxFeedPage)}
	for _, r := range raw.Results {
		if it, ok := r.item(media); ok {
			out.Items = append(out.Items, it)
		}
	}
	return out, nil
}

func feedMedia(media string) bool { return media == "movie" || media == "tv" }

// Trending reads /3/trending/{media}/{window}.
func (c *Client) Trending(ctx context.Context, media, window string, page int) (FeedPage, error) {
	if !feedMedia(media) || (window != "day" && window != "week") {
		return FeedPage{}, errors.New("invalid trending feed")
	}
	return c.paged(ctx, media, nil, page, "3", "trending", media, window)
}

var charts = map[string][]string{
	"movie": {"popular", "top_rated", "upcoming", "now_playing"},
	"tv":    {"popular", "top_rated", "airing_today", "on_the_air"},
}

var regionPattern = regexp.MustCompile(`^[A-Z]{2}$`)

// ValidRegion reports whether region is an ISO 3166-1 alpha-2 style code.
func ValidRegion(region string) bool { return regionPattern.MatchString(region) }

// Chart reads one of the documented /3/movie/* or /3/tv/* chart lists.
// The region is sent only to movie charts, where TMDB documents it.
func (c *Client) Chart(ctx context.Context, media, chart, region string, page int) (FeedPage, error) {
	if !feedMedia(media) || !slices.Contains(charts[media], chart) || (region != "" && !ValidRegion(region)) {
		return FeedPage{}, errors.New("invalid chart feed")
	}
	q := url.Values{}
	if region != "" && media == "movie" {
		q.Set("region", region)
	}
	return c.paged(ctx, media, q, page, "3", media, chart)
}

// Charts lists the supported chart names per media kind.
func Charts(media string) []string { return slices.Clone(charts[media]) }

// DiscoverQuery is the bounded subset of /3/discover parameters used by
// streaming-service and curated feeds.
type DiscoverQuery struct {
	Providers     []int64 // with_watch_providers, OR-joined
	Region        string  // watch_region (required with providers)
	Monetization  string  // with_watch_monetization_types
	Genres        []int   // with_genres, OR-joined
	WithoutGenres []int
	MinRating     float64
	MinVotes      int
	Language      string // with_original_language
	SortBy        string
	DateFrom      string // YYYY-MM-DD, release or first air date
	DateTo        string
}

var (
	sortValues   = []string{"popularity.desc", "vote_average.desc", "vote_count.desc", "primary_release_date.desc", "first_air_date.desc", "revenue.desc"}
	monetization = []string{"flatrate", "free", "ads", "rent", "buy"}
	datePattern  = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	langPattern  = regexp.MustCompile(`^[a-z]{2}$`)
)

func joinInts[T int | int64](values []T, sep string) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = strconv.FormatInt(int64(v), 10)
	}
	return strings.Join(parts, sep)
}

// Values validates the query and renders the documented parameters.
func (d DiscoverQuery) Values(media string) (url.Values, error) {
	q := url.Values{"include_adult": {"false"}}
	if len(d.Providers) > 0 {
		if !ValidRegion(d.Region) || len(d.Providers) > 20 {
			return nil, errors.New("streaming providers need a region and at most 20 services")
		}
		for _, p := range d.Providers {
			if !validID(p) {
				return nil, errors.New("invalid provider ID")
			}
		}
		q.Set("with_watch_providers", joinInts(d.Providers, "|"))
		q.Set("watch_region", d.Region)
		if d.Monetization != "" {
			if !slices.Contains(monetization, d.Monetization) {
				return nil, errors.New("invalid monetization type")
			}
			q.Set("with_watch_monetization_types", d.Monetization)
		}
	} else if d.Region != "" || d.Monetization != "" {
		return nil, errors.New("region and monetization apply only with providers")
	}
	for _, list := range [][]int{d.Genres, d.WithoutGenres} {
		if len(list) > 10 {
			return nil, errors.New("too many genres")
		}
		for _, g := range list {
			if g <= 0 || g > 1<<20 {
				return nil, errors.New("invalid genre ID")
			}
		}
	}
	if len(d.Genres) > 0 {
		q.Set("with_genres", joinInts(d.Genres, "|"))
	}
	if len(d.WithoutGenres) > 0 {
		q.Set("without_genres", joinInts(d.WithoutGenres, ","))
	}
	if d.MinRating < 0 || d.MinRating > 10 || d.MinVotes < 0 || d.MinVotes > 1_000_000 {
		return nil, errors.New("rating filters out of range")
	}
	if d.MinRating > 0 {
		q.Set("vote_average.gte", strconv.FormatFloat(d.MinRating, 'f', 1, 64))
	}
	if d.MinVotes > 0 {
		q.Set("vote_count.gte", strconv.Itoa(d.MinVotes))
	}
	if d.Language != "" {
		if !langPattern.MatchString(d.Language) {
			return nil, errors.New("invalid original language")
		}
		q.Set("with_original_language", d.Language)
	}
	sort := d.SortBy
	if sort == "" {
		sort = "popularity.desc"
	}
	if !slices.Contains(sortValues, sort) {
		return nil, errors.New("invalid sort order")
	}
	if media == "tv" && sort == "primary_release_date.desc" {
		sort = "first_air_date.desc"
	}
	if media == "movie" && sort == "first_air_date.desc" {
		sort = "primary_release_date.desc"
	}
	q.Set("sort_by", sort)
	for i, v := range []string{d.DateFrom, d.DateTo} {
		if v == "" {
			continue
		}
		if !datePattern.MatchString(v) {
			return nil, errors.New("invalid date filter")
		}
		key := map[string][2]string{"movie": {"primary_release_date.gte", "primary_release_date.lte"}, "tv": {"first_air_date.gte", "first_air_date.lte"}}[media][i]
		q.Set(key, v)
	}
	return q, nil
}

// Discover reads /3/discover/{media} with a validated query.
func (c *Client) Discover(ctx context.Context, media string, d DiscoverQuery, page int) (FeedPage, error) {
	if !feedMedia(media) {
		return FeedPage{}, errors.New("invalid discover feed")
	}
	q, err := d.Values(media)
	if err != nil {
		return FeedPage{}, err
	}
	return c.paged(ctx, media, q, page, "3", "discover", media)
}

// ListItems reads a public TMDB v3 list. The documented response has no
// pagination fields, so one request returns everything TMDB includes.
func (c *Client) ListItems(ctx context.Context, id int64) (name string, items []FeedItem, err error) {
	if !validID(id) {
		return "", nil, errors.New("invalid TMDB list ID")
	}
	var raw struct {
		Name  string    `json:"name"`
		Items []feedRow `json:"items"`
	}
	if err := c.get(ctx, nil, &raw, "3", "list", strconv.FormatInt(id, 10)); err != nil {
		return "", nil, err
	}
	if len(raw.Items) > 5000 {
		return "", nil, ErrContract
	}
	for _, r := range raw.Items {
		if r.MediaType == "" {
			continue // a list row without a media type cannot be placed safely
		}
		if it, ok := r.item(r.MediaType); ok {
			items = append(items, it)
		}
	}
	return strings.TrimSpace(raw.Name), items, nil
}

// Provider is one streaming service from /3/watch/providers/{media}.
type Provider struct {
	ID       int64  `json:"provider_id"`
	Name     string `json:"provider_name"`
	Priority int    `json:"display_priority"`
	Logo     string `json:"logo_path,omitempty"`
}

// WatchProviders lists the services TMDB reports for one region. The data
// is supplied to TMDB by JustWatch; attribution must accompany its display.
func (c *Client) WatchProviders(ctx context.Context, media, region string) ([]Provider, error) {
	if !feedMedia(media) || !ValidRegion(region) {
		return nil, errors.New("invalid provider lookup")
	}
	var raw struct {
		Results []Provider `json:"results"`
	}
	if err := c.get(ctx, url.Values{"watch_region": {region}}, &raw, "3", "watch", "providers", media); err != nil {
		return nil, err
	}
	if len(raw.Results) > 2000 {
		return nil, ErrContract
	}
	out := raw.Results[:0]
	for _, p := range raw.Results {
		p.Name = strings.TrimSpace(p.Name)
		if validID(p.ID) && p.Name != "" && len(p.Name) <= 120 {
			out = append(out, p)
		}
	}
	slices.SortStableFunc(out, func(a, b Provider) int { return a.Priority - b.Priority })
	return out, nil
}
