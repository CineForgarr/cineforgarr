package newznab

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// The recent feed asks for the newest items with no query or ID, keeps the
// identity attributes RSS matching needs, and applies the same capability,
// URL-safety and identity rules as searches.
func TestRecentPageReadsFeedWithoutQuery(t *testing.T) {
	var asked []string
	c, s := local(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch q.Get("t") {
		case "caps":
			fmt.Fprint(w, `<caps><limits max="5"/><searching><movie-search available="yes" supportedParams="q,imdbid"/><tv-search available="no"/></searching></caps>`)
		case "movie":
			asked = append(asked, r.URL.RawQuery)
			for _, k := range []string{"q", "imdbid", "tmdbid", "tvdbid", "season", "ep"} {
				if q.Has(k) {
					t.Errorf("recent feed sent %s", k)
				}
			}
			if q.Get("limit") != "5" || q.Get("offset") != "0" || q.Get("cat") != "2000" {
				t.Errorf("unexpected parameters %v", q)
			}
			fmt.Fprint(w, `<rss xmlns:newznab="http://www.newznab.com/DTD/2010/feeds/attributes/"><channel>
<item><title>Fixture.Forge.Movie.2024.1080p.WEB-DL</title><guid>r1</guid><enclosure url="https://indexer.example/get/r1" length="10"/><newznab:attr name="imdb" value="9000010"/><newznab:attr name="tmdbid" value="900001"/></item>
<item><title>Fixture.Forge.Movie.2024.1080p.WEB-DL</title><guid>r1</guid><enclosure url="https://indexer.example/get/r1" length="10"/></item>
</channel></rss>`)
		default:
			http.Error(w, "unexpected", 400)
		}
	}), Options{MaxResults: 50})
	defer s.Close()
	page, err := c.RecentPage(context.Background(), "movie", "2000", 0)
	if err != nil || len(page.Results) != 1 || len(asked) != 1 {
		t.Fatalf("recent: %+v %v asked=%v", page, err, asked)
	}
	r := page.Results[0]
	if r.Attributes["imdb"] != "9000010" || r.Attributes["tmdbid"] != "900001" || !strings.HasPrefix(r.ID, "sha256:") {
		t.Fatalf("result %+v", r)
	}
	if _, err := c.RecentPage(context.Background(), "tvsearch", "", 0); err == nil || err.(*Fault).Kind != ErrUnsupported {
		t.Fatalf("unsupported TV feed: %v", err)
	}
	for _, bad := range [][2]string{{"search", ""}, {"caps", ""}, {"movie", "20;00"}} {
		if _, err := c.RecentPage(context.Background(), bad[0], bad[1], 0); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if len(asked) != 1 {
		t.Fatalf("invalid requests reached the indexer: %v", asked)
	}
}
