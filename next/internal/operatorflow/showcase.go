package operatorflow

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

// The showcase catalog is an optional, larger synthetic catalog for an
// isolated owner demo. It extends the fixture runtime only when explicitly
// enabled (CF_FIXTURE_SHOWCASE=on, which requires fixture acquisition), so
// the eight-title fixture catalog and its tests are unchanged by default.
// Every title is fictional. Nothing here uses the network or real media.

var showcaseOn atomic.Bool

// EnableShowcase turns on the showcase catalog for this process.
func EnableShowcase() { showcaseOn.Store(true) }

// ShowcaseEnabled reports whether the showcase catalog is on.
func ShowcaseEnabled() bool { return showcaseOn.Load() }

// fixtureDailyLimit is the simulated pipeline's daily submission budget. The
// plain fixture keeps 30; the showcase seeds about sixty titles on day one,
// and with 30 the series would wait until the next UTC day.
func fixtureDailyLimit() int {
	if ShowcaseEnabled() {
		return 150
	}
	return 30
}

// Showcase identifiers stay inside the six-digit range the fixture release
// references accept: movies 910001-910099, series 920001-920099.
const (
	showcaseMovieBase  = 910000
	showcaseSeriesBase = 920000
)

type showcaseMovie struct {
	title string
	// year is informational only; the release date comes from age.
	year int
	// age is days before "now" for released titles; a negative age is a
	// future release date.
	age int
	// noRelease titles have no release on the simulated indexer.
	noRelease bool
	// slow titles stay downloading for a while after submission.
	slow time.Duration
}

type showcaseSeries struct {
	title      string
	seasons    []int // episodes per season
	continuing bool
	noRelease  bool
	// firstAir is days before "now" that season 1 started.
	firstAir int
}

// showcaseMovies: the first 40 are seeded into the demo library; the rest
// stay catalog-only for Add a title and Discover.
var showcaseMovies = []showcaseMovie{
	{title: "The Ashen Crown", year: 2024, age: 410},
	{title: "The Copper Garden", year: 2023, age: 820},
	{title: "Duskborne", year: 2025, age: 150},
	{title: "Ember Oath", year: 2022, age: 1300},
	{title: "The Gilded Thieves", year: 2021, age: 1700},
	{title: "Glass Meridian", year: 2024, age: 300},
	{title: "High Desert", year: 2019, age: 2500},
	{title: "Hollow Pines", year: 2020, age: 2200},
	{title: "Lantern Street", year: 2023, age: 700},
	{title: "The Last Cartographer", year: 2025, age: 90},
	{title: "Neon Requiem", year: 2022, age: 1400},
	{title: "Orbital Silence", year: 2026, age: 40, slow: 3 * time.Hour},
	{title: "Paper Lanterns", year: 2018, age: 2900},
	{title: "Quiet Machines", year: 2024, age: 500},
	{title: "The Velvet Heist", year: 2023, age: 600},
	{title: "Wildmark", year: 2025, age: 200},
	{title: "Brass Orchard", year: 2021, age: 1600},
	{title: "Night Ferry", year: 2020, age: 2100},
	{title: "The Bellwright", year: 2026, age: 25, slow: 40 * time.Minute},
	{title: "Paper Moons", year: 2017, age: 3300, noRelease: true},
	{title: "The Long Thaw", year: 2022, age: 1200},
	{title: "Midnight Assay", year: 2024, age: 380},
	{title: "The Salt Road", year: 2016, age: 3700},
	{title: "Cinder and Rye", year: 2023, age: 640},
	{title: "A Map of Embers", year: 2025, age: 120},
	{title: "The Quiet Hour", year: 2019, age: 2600, noRelease: true},
	{title: "Hearthstone", year: 2021, age: 1800},
	{title: "The Ninth Lamp", year: 2024, age: 450},
	{title: "Glasswater", year: 2022, age: 1100},
	{title: "River of Kings", year: 2018, age: 3000},
	{title: "The Iron Meridian", year: 2025, age: 60, slow: 90 * time.Minute},
	{title: "Ember Road", year: 2026, age: 12, slow: 2 * time.Hour},
	{title: "Lanternfall", year: 2020, age: 2300},
	{title: "The Clockmaker's Daughter", year: 2023, age: 760},
	{title: "Silver Vale", year: 2021, age: 1500},
	{title: "Thornfield Run", year: 2024, age: 330, noRelease: true},
	{title: "The Weight of Gold", year: 2027, age: -40},
	{title: "The Seventh Bell", year: 2027, age: -95},
	{title: "Moth and Flame", year: 2027, age: -150},
	{title: "The Tin Crown", year: 2022, age: 1250},
	// Catalog-only.
	{title: "Copperline", year: 2025, age: 210},
	{title: "The Forgotten Shore", year: 2024, age: 520},
	{title: "Hollow Moon", year: 2026, age: 70},
	{title: "Gilt Edge", year: 2023, age: 900},
	{title: "Marrow Street", year: 2025, age: 160},
	{title: "Summer of Sparks", year: 2026, age: 30},
	{title: "The Lanternkeeper", year: 2019, age: 2700},
	{title: "Lantern Fields", year: 2026, age: 18},
	{title: "Kettle and Crown", year: 2024, age: 410},
	{title: "The Brightforge", year: 2025, age: 100},
}

// ShowcaseLibraryMovies is how many showcase movies the demo seed adds.
const ShowcaseLibraryMovies = 40

var showcaseSeriesList = []showcaseSeries{
	{title: "Iron Vigil", seasons: []int{8, 8}, firstAir: 700},
	{title: "Starfall Station", seasons: []int{6}, continuing: true, firstAir: 21},
	{title: "Kingdom of Wolves", seasons: []int{8, 8, 6}, firstAir: 1400},
	{title: "Harbor Lights", seasons: []int{6}, firstAir: 300},
	{title: "Northline", seasons: []int{7}, firstAir: 500},
	{title: "The Obsidian Court", seasons: []int{8, 6}, firstAir: 900},
	{title: "Saltwind", seasons: []int{5}, firstAir: 260},
	{title: "Tidebreaker", seasons: []int{6}, continuing: true, firstAir: 14},
	{title: "Saltwater Kings", seasons: []int{6, 6}, firstAir: 1000},
	{title: "Hollowmere", seasons: []int{8}, noRelease: true, firstAir: 120},
	{title: "Station Nine", seasons: []int{6}, firstAir: 420},
	{title: "The Lamplighters", seasons: []int{4}, firstAir: 180},
	{title: "Ironwood", seasons: []int{6}, firstAir: 640},
	{title: "The Cartographers' Guild", seasons: []int{8}, continuing: true, firstAir: 35},
	{title: "Embers of Aldmoor", seasons: []int{6, 6}, firstAir: 1200},
	{title: "The Long Watch", seasons: []int{5}, firstAir: 800},
	{title: "Riverlight", seasons: []int{6}, firstAir: 350},
	{title: "Foundry Row", seasons: []int{4}, firstAir: 90},
	{title: "The Glass Archive", seasons: []int{6}, firstAir: 560},
	{title: "Sparrowmarch", seasons: []int{3}, firstAir: 45},
	// Catalog-only.
	{title: "Copper Tide", seasons: []int{6}, firstAir: 200},
	{title: "Coldharbour", seasons: []int{8}, firstAir: 330},
	{title: "Tinker's Folly", seasons: []int{5}, firstAir: 60},
	{title: "Night Shift at Meridian", seasons: []int{6}, continuing: true, firstAir: 10},
	{title: "Gallows Hill", seasons: []int{6}, firstAir: 480},
}

// ShowcaseLibrarySeries is how many showcase series the demo seed adds.
const ShowcaseLibrarySeries = 20

// showcaseDay anchors relative dates to the day the process started, so a
// running demo reports stable dates.
var showcaseDay = time.Now().UTC().Truncate(24 * time.Hour)

func showcaseMovieAt(id int64) (showcaseMovie, bool) {
	i := id - showcaseMovieBase - 1
	if !showcaseOn.Load() || i < 0 || i >= int64(len(showcaseMovies)) {
		return showcaseMovie{}, false
	}
	return showcaseMovies[i], true
}

func showcaseSeriesAt(id int64) (showcaseSeries, bool) {
	i := id - showcaseSeriesBase - 1
	if !showcaseOn.Load() || i < 0 || i >= int64(len(showcaseSeriesList)) {
		return showcaseSeries{}, false
	}
	return showcaseSeriesList[i], true
}

func showcaseMovieMetadata(id int64) (movies.Metadata, bool) {
	m, ok := showcaseMovieAt(id)
	if !ok {
		return movies.Metadata{}, false
	}
	return movies.Metadata{TMDBID: id, Title: m.title, ReleaseDate: m.released().Format(time.DateOnly)}, true
}

// released is the release date, relative to the day the process started.
func (m showcaseMovie) released() time.Time { return showcaseDay.AddDate(0, 0, -m.age) }

// showcaseEpisodeID keeps episode identifiers unique across seasons.
func showcaseEpisodeID(series int64, season, episode int) int64 {
	return series*1000 + int64(season)*100 + int64(episode)
}

// fixtureEpisodeID is the episode identifier used by the fixture runtime.
func fixtureEpisodeID(series int64, season, episode int) int64 {
	if _, ok := showcaseSeriesAt(series); ok {
		return showcaseEpisodeID(series, season, episode)
	}
	return series*10 + int64(episode)
}

func showcaseSeriesMetadata(id int64) (television.Series, bool) {
	s, ok := showcaseSeriesAt(id)
	if !ok {
		return television.Series{}, false
	}
	out := television.Series{TMDBID: id, TVDBID: id, Title: s.title, Status: television.Ended}
	if s.continuing {
		out.Status = television.Continuing
	}
	// Seasons air back to back, one episode a week, with a gap between them.
	day := showcaseDay.AddDate(0, 0, -s.firstAir)
	for season, count := range s.seasons {
		n := season + 1
		out.Seasons = append(out.Seasons, n)
		for e := 1; e <= count; e++ {
			out.Episodes = append(out.Episodes, television.Episode{ID: showcaseEpisodeID(id, n, e),
				Number: television.Number{Season: n, Episode: e}, Title: showcaseEpisodeTitle(s.title, n, e),
				AirDate: day.Format(time.DateOnly)})
			day = day.AddDate(0, 0, 7)
		}
		day = day.AddDate(0, 0, 120)
	}
	return out, true
}

var episodeWords = []string{"The Spark", "Cold Iron", "Embers", "The Anvil", "Quench", "Gilt", "The Long Night", "Smoke and Glass", "Tempering", "The Crucible"}

func showcaseEpisodeTitle(series string, season, episode int) string {
	return episodeWords[(len(series)+season*3+episode)%len(episodeWords)]
}

func showcaseMovieIDs() []int64 {
	if !showcaseOn.Load() {
		return nil
	}
	out := make([]int64, len(showcaseMovies))
	for i := range out {
		out[i] = showcaseMovieBase + int64(i) + 1
	}
	return out
}

func showcaseSeriesIDs() []int64 {
	if !showcaseOn.Load() {
		return nil
	}
	out := make([]int64, len(showcaseSeriesList))
	for i := range out {
		out[i] = showcaseSeriesBase + int64(i) + 1
	}
	return out
}

// showcaseSeasonOne returns how many season 1 episodes a showcase series
// has, and whether the simulated indexer offers releases for it.
func showcaseSeasonOne(id int64) (count int, offered bool, ok bool) {
	s, found := showcaseSeriesAt(id)
	if !found {
		return 0, false, false
	}
	return s.seasons[0], !s.noRelease, true
}

func showcaseMovieRelease(id int64) (title string, offered bool, ok bool) {
	m, found := showcaseMovieAt(id)
	if !found {
		return "", false, false
	}
	if m.noRelease || m.age < 0 {
		return "", false, true
	}
	return fmt.Sprintf("%s.%d.1080p.WEB-DL.H264", dotted(m.title), m.released().Year()), true, true
}

func dotted(title string) string {
	out := make([]rune, 0, len(title))
	for _, r := range title {
		switch {
		case r == ' ':
			out = append(out, '.')
		case r == '\'':
		default:
			out = append(out, r)
		}
	}
	return string(out)
}

// slowReady holds "slow" showcase downloads back for a while after the
// simulated download client first reports them. It is process-local: a
// restart lets them finish.
var slowReady sync.Map // receipt -> time.Time

func showcaseHeld(id int64, receipt string, now time.Time) bool {
	m, ok := showcaseMovieAt(id)
	if !ok || m.slow == 0 {
		return false
	}
	first, _ := slowReady.LoadOrStore(receipt, now)
	return now.Sub(first.(time.Time)) < m.slow
}

// fixtureMaxEpisode is the highest season 1 episode the fixture runtime can
// select interactively.
func fixtureMaxEpisode(series int64) int {
	if count, _, ok := showcaseSeasonOne(series); ok {
		return min(count, 9)
	}
	return 3
}
