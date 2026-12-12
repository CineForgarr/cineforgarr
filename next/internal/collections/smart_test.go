package collections

import "testing"

func TestSmartCollectionRulesAreDeterministicAndConjunctive(t *testing.T) {
	popularity := 10.0
	r := Rule{YearFrom: 2000, YearTo: 2020, GenresAll: []string{"Drama"}, GenresAny: []string{"Mystery", "Sci-Fi"}, GenresNone: []string{"Horror"}, MinPopularity: &popularity}
	for _, tc := range []struct {
		name  string
		movie Movie
		want  bool
	}{
		{"match", Movie{TMDBID: 1, Year: 2010, Genres: []string{"drama", "Mystery"}, Popularity: 10}, true},
		{"outside range", Movie{TMDBID: 1, Year: 2021, Genres: []string{"Drama", "Mystery"}, Popularity: 99}, false},
		{"missing all genre", Movie{TMDBID: 1, Year: 2010, Genres: []string{"Mystery"}, Popularity: 99}, false},
		{"missing any genre", Movie{TMDBID: 1, Year: 2010, Genres: []string{"Drama"}, Popularity: 99}, false},
		{"excluded genre", Movie{TMDBID: 1, Year: 2010, Genres: []string{"Drama", "Mystery", "Horror"}, Popularity: 99}, false},
		{"below threshold", Movie{TMDBID: 1, Year: 2010, Genres: []string{"Drama", "Mystery"}, Popularity: 9.99}, false},
		{"missing identity", Movie{Year: 2010, Genres: []string{"Drama", "Mystery"}, Popularity: 99}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Match(r, tc.movie); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

func TestSmartCollectionRejectsEmptyAndInvalidRules(t *testing.T) {
	for _, r := range []Rule{{}, {YearFrom: 2040, YearTo: 2020}, {GenresAny: []string{"  "}}} {
		if r.Validate() == nil || Match(r, Movie{TMDBID: 1, Year: 2025, Genres: []string{"Comedy"}}) {
			t.Fatalf("accepted %+v", r)
		}
	}
}
