package feeds

import (
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
)

func itoa(n int) string            { return strconv.Itoa(n) }
func formatFloat(f float64) string { return strconv.FormatFloat(f, 'f', 1, 64) }

// ParsedList is a recognised list URL. The URL itself is never fetched:
// only the documented API for the recognised provider is used, and only
// when that provider is connected.
type ParsedList struct {
	Provider  string               `json:"provider"`
	Kind      discovery.FeedKind   `json:"kind,omitempty"`
	Params    discovery.FeedParams `json:"params"`
	Canonical string               `json:"canonical_url"`
	// Media is set when the URL fixes it; otherwise the operator chooses.
	Media discovery.Media `json:"media,omitempty"`
	// Supported is false for recognised providers without a verified
	// official list contract; Reason explains what to do instead.
	Supported bool   `json:"supported"`
	Reason    string `json:"reason,omitempty"`
	Label     string `json:"label"`
}

var (
	tmdbListPath   = regexp.MustCompile(`^/list/([1-9][0-9]{0,9})(?:-[A-Za-z0-9-]{0,120})?/?$`)
	traktListPath  = regexp.MustCompile(`^/lists/([A-Za-z0-9][A-Za-z0-9_.-]{0,99})/?$`)
	traktUserList  = regexp.MustCompile(`^/users/([A-Za-z0-9][A-Za-z0-9_.-]{0,99})/lists/([A-Za-z0-9][A-Za-z0-9_.-]{0,99})/?$`)
	traktWatchlist = regexp.MustCompile(`^/users/([A-Za-z0-9][A-Za-z0-9_.-]{0,99})/watchlist/?$`)
	mdblistPath    = regexp.MustCompile(`^/lists/([A-Za-z0-9][A-Za-z0-9_.-]{0,99})/([A-Za-z0-9][A-Za-z0-9_.-]{0,99})/?$`)
	imdbListPath   = regexp.MustCompile(`^/(?:[a-z]{2}(?:-[a-z]{2})?/)?(list/ls[0-9]{6,12}|user/ur[0-9]{6,12}/watchlist|chart/[a-z]+)/?$`)
	simklPath      = regexp.MustCompile(`^/`)
)

// ParseListURL recognises a pasted list URL. It accepts only https URLs on
// known provider hosts, without credentials, ports or IP addresses.
func ParseListURL(raw string) (ParsedList, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 300 {
		return ParsedList{}, errors.New("paste a list address up to 300 characters long")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Opaque != "" {
		return ParsedList{}, errors.New("use the list's full https:// address")
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	path := u.EscapedPath()
	canonical := func(p string) string { return "https://" + host + p }
	switch host {
	case "themoviedb.org":
		m := tmdbListPath.FindStringSubmatch(path)
		if m == nil {
			return ParsedList{}, errors.New("TMDB addresses must look like https://www.themoviedb.org/list/12345")
		}
		return ParsedList{Provider: "tmdb", Kind: discovery.FeedTMDBList, Params: discovery.FeedParams{ListID: m[1], URL: canonical("/list/" + m[1])},
			Canonical: canonical("/list/" + m[1]), Supported: true, Label: "TMDB list " + m[1]}, nil
	case "trakt.tv":
		if m := traktListPath.FindStringSubmatch(path); m != nil {
			return ParsedList{Provider: "trakt", Kind: discovery.FeedTraktList, Params: discovery.FeedParams{ListID: m[1], URL: canonical("/lists/" + m[1])},
				Canonical: canonical("/lists/" + m[1]), Supported: true, Label: "Trakt list " + m[1]}, nil
		}
		if m := traktUserList.FindStringSubmatch(path); m != nil {
			p := "/users/" + m[1] + "/lists/" + m[2]
			return ParsedList{Provider: "trakt", Kind: discovery.FeedTraktList, Params: discovery.FeedParams{User: m[1], ListID: m[2], URL: canonical(p)},
				Canonical: canonical(p), Supported: true, Label: "Trakt list " + m[2] + " by " + m[1]}, nil
		}
		if m := traktWatchlist.FindStringSubmatch(path); m != nil {
			return ParsedList{Provider: "trakt", Canonical: canonical("/users/" + m[1] + "/watchlist"), Label: "Trakt watchlist of " + m[1],
				Reason: "Trakt watchlists are not supported yet: whether a watchlist can be read without the owner signing in was not verified. Make a public Trakt list instead and paste its address."}, nil
		}
		return ParsedList{}, errors.New("Trakt addresses must be a public list, such as https://trakt.tv/users/name/lists/list-name")
	case "mdblist.com":
		if m := mdblistPath.FindStringSubmatch(path); m != nil {
			p := "/lists/" + m[1] + "/" + m[2]
			return ParsedList{Provider: "mdblist", Kind: discovery.FeedMDBList, Params: discovery.FeedParams{User: m[1], ListID: m[2], URL: canonical(p)},
				Canonical: canonical(p), Supported: true, Label: "MDBList " + m[2] + " by " + m[1]}, nil
		}
		return ParsedList{}, errors.New("MDBList addresses look like https://mdblist.com/lists/name/list-name")
	case "imdb.com", "m.imdb.com":
		if m := imdbListPath.FindStringSubmatch(path); m != nil {
			return ParsedList{Provider: "imdb", Canonical: canonical("/" + m[1]), Label: "IMDb " + m[1],
				Reason: "IMDb has no official public API for lists or charts (its data is licensed through AWS Data Exchange), and Cineforgarr does not scrape web pages. Use a TMDB or Trakt list with the same titles."}, nil
		}
		return ParsedList{}, errors.New("IMDb addresses look like https://www.imdb.com/list/ls012345678")
	case "simkl.com":
		if simklPath.MatchString(path) {
			return ParsedList{Provider: "simkl", Canonical: canonical(path), Label: "Simkl page",
				Reason: "Simkl's custom-list API was not verified. Simkl Trending charts are available as one-click feeds instead."}, nil
		}
	}
	return ParsedList{}, errors.New("this address is not a recognised list. Supported: TMDB lists, public Trakt lists and public MDBList lists")
}
