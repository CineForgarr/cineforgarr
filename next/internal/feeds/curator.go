package feeds

import (
	"slices"
	"strings"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/tmdb"
)

// Collection is a built-in Curator collection. Each one is a transparent
// TMDB discover query (genres, rating and vote floors, recency) rather than a
// hand-picked or copied list, so its contents come from TMDB at sync time
// and the definition can be shown to the operator as-is.
type Collection struct {
	Key         string          `json:"key"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Media       discovery.Media `json:"media"`
	Tags        []string        `json:"tags"`
	// Explain is the plain-language query shown in the browser.
	Explain string `json:"explain"`

	query tmdb.DiscoverQuery
	// recentDays, when set, limits titles to the last N days.
	recentDays int
}

func movieCollection(key, title, desc string, tags []string, genres []int, rating float64, votes int) Collection {
	return Collection{Key: key, Title: title, Description: desc, Media: discovery.Movie, Tags: tags,
		query: tmdb.DiscoverQuery{Genres: genres, MinRating: rating, MinVotes: votes, SortBy: "vote_count.desc"}}
}

func seriesCollection(key, title, desc string, tags []string, genres []int, rating float64, votes int) Collection {
	return Collection{Key: key, Title: title, Description: desc, Media: discovery.Series, Tags: tags,
		query: tmdb.DiscoverQuery{Genres: genres, MinRating: rating, MinVotes: votes, SortBy: "vote_count.desc"}}
}

var collections = func() []Collection {
	out := []Collection{
		movieCollection("acclaimed-dramas", "Acclaimed dramas", "Dramas with strong ratings from a large audience.", []string{"drama", "acclaimed", "classics"}, []int{18}, 7.6, 2000),
		movieCollection("crowd-pleasing-comedies", "Crowd-pleasing comedies", "Well-liked comedies that many people have rated.", []string{"comedy", "light", "fun"}, []int{35}, 7.0, 1500),
		movieCollection("thrillers", "Edge-of-your-seat thrillers", "Highly rated thrillers.", []string{"thriller", "suspense"}, []int{53}, 7.0, 1500),
		movieCollection("science-fiction", "Essential science fiction", "Science fiction with a broad, positive audience.", []string{"sci-fi", "science fiction", "space"}, []int{878}, 7.0, 2000),
		movieCollection("animated-favourites", "Animated favourites", "Animated features with high ratings.", []string{"animation", "family", "kids"}, []int{16}, 7.2, 800),
		movieCollection("crime-classics", "Crime stories", "Well-rated crime films.", []string{"crime", "heist", "mystery"}, []int{80}, 7.3, 1500),
		movieCollection("documentaries", "Documentaries worth your time", "Highly rated documentaries.", []string{"documentary", "true story"}, []int{99}, 7.4, 300),
		movieCollection("horror-essentials", "Horror essentials", "Horror with strong ratings.", []string{"horror", "scary"}, []int{27}, 6.9, 1000),
		movieCollection("war-stories", "War stories", "Highly rated war films.", []string{"war", "history"}, []int{10752}, 7.3, 800),
		movieCollection("westerns", "Westerns", "Well-rated westerns.", []string{"western", "classics"}, []int{37}, 7.0, 400),
		movieCollection("romance", "Romance", "Highly rated romantic films.", []string{"romance", "date night"}, []int{10749}, 7.2, 1000),
		movieCollection("fantasy-adventures", "Fantasy adventures", "Fantasy and adventure with broad appeal.", []string{"fantasy", "adventure", "epic"}, []int{14, 12}, 7.0, 2000),
		seriesCollection("prestige-drama-series", "Prestige drama series", "Drama series with outstanding ratings.", []string{"drama", "series", "acclaimed"}, []int{18}, 8.0, 800),
		seriesCollection("comedy-series", "Comedy series", "Highly rated comedy series.", []string{"comedy", "sitcom", "series"}, []int{35}, 7.8, 500),
		seriesCollection("scifi-fantasy-series", "Sci-fi and fantasy series", "Science fiction and fantasy series.", []string{"sci-fi", "fantasy", "series"}, []int{10765}, 7.8, 500),
		seriesCollection("crime-series", "Crime series", "Highly rated crime series.", []string{"crime", "detective", "series"}, []int{80}, 8.0, 500),
		seriesCollection("kids-series", "Series for kids", "Animated and kids' series with good ratings.", []string{"kids", "family", "animation", "series"}, []int{10762, 16}, 7.0, 100),
		seriesCollection("documentary-series", "Documentary series", "Highly rated documentary series.", []string{"documentary", "series", "nature"}, []int{99}, 8.0, 150),
	}
	recent := movieCollection("recent-well-reviewed", "Recent and well reviewed", "Movies from the last year with good early ratings.", []string{"new", "recent"}, nil, 7.0, 300)
	recent.query.SortBy = "popularity.desc"
	recent.recentDays = 365
	family := movieCollection("family-night", "Family movie night", "Family films with good ratings, no horror.", []string{"family", "kids", "animation"}, []int{10751}, 6.8, 500)
	family.query.WithoutGenres = []int{27}
	out = append(out, recent, family)
	for i := range out {
		out[i].Explain = explain(out[i])
	}
	return out
}()

func explain(c Collection) string {
	var parts []string
	if len(c.query.Genres) > 0 {
		parts = append(parts, "genre: "+strings.Join(GenreNames(c.query.Genres), " or "))
	}
	if len(c.query.WithoutGenres) > 0 {
		parts = append(parts, "not "+strings.Join(GenreNames(c.query.WithoutGenres), ", "))
	}
	if c.query.MinRating > 0 {
		parts = append(parts, "TMDB rating ≥ "+strings.TrimRight(strings.TrimRight(formatFloat(c.query.MinRating), "0"), "."))
	}
	if c.query.MinVotes > 0 {
		parts = append(parts, "at least "+itoa(c.query.MinVotes)+" votes")
	}
	if c.recentDays > 0 {
		parts = append(parts, "released in the last "+itoa(c.recentDays)+" days")
	}
	return "TMDB discover · " + strings.Join(parts, " · ")
}

// Collections returns the Curator collections matching q (title,
// description or tag; empty q returns all), optionally for one media kind.
// Title matches come first, then tag matches, then description matches.
func Collections(q string, media discovery.Media) []Collection {
	q = strings.ToLower(strings.TrimSpace(q))
	type hit struct {
		c     Collection
		score int
	}
	var hits []hit
	for _, c := range collections {
		if media != "" && c.Media != media {
			continue
		}
		score := 0
		switch {
		case q == "":
		case strings.Contains(strings.ToLower(c.Title), q):
			score = 0
		case slices.ContainsFunc(c.Tags, func(t string) bool { return strings.Contains(t, q) }):
			score = 1
		case strings.Contains(strings.ToLower(c.Description), q):
			score = 2
		default:
			continue
		}
		hits = append(hits, hit{c, score})
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return a.score - b.score })
	out := make([]Collection, len(hits))
	for i, h := range hits {
		out[i] = h.c
	}
	return out
}

// CollectionByKey finds a Curator collection.
func CollectionByKey(key string) (Collection, bool) {
	i := slices.IndexFunc(collections, func(c Collection) bool { return c.Key == key })
	if i < 0 {
		return Collection{}, false
	}
	return collections[i], true
}

// Query returns the discover query for a given day.
func (c Collection) Query(now time.Time) tmdb.DiscoverQuery {
	q := c.query
	q.Genres, q.WithoutGenres = slices.Clone(q.Genres), slices.Clone(q.WithoutGenres)
	if c.recentDays > 0 {
		q.DateFrom = now.UTC().AddDate(0, 0, -c.recentDays).Format(time.DateOnly)
		q.DateTo = now.UTC().Format(time.DateOnly)
	}
	return q
}
