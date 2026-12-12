package movies

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestLibraryNameSanitizesPartsAndRequiresExplicitEdition(t *testing.T) {
	meta := Metadata{TMDBID: 42, Title: "Film: Part / Two", ReleaseDate: "2024-03-17"}
	folder, base, err := meta.LibraryName(TitleYearTMDB, "directors-cut")
	if err != nil || folder != "Film Part Two (2024) {tmdb-42}" || base != "Film Part Two (2024) {tmdb-42} [Director's Cut]" {
		t.Fatalf("folder=%q base=%q err=%v", folder, base, err)
	}
	if _, _, err := meta.LibraryName(TitleYear, "../arbitrary"); err == nil {
		t.Fatal("accepted arbitrary edition path")
	}
	meta.Title = strings.Repeat("劇", 70)
	folder, _, err = meta.LibraryName(TitleYearTMDB, "")
	if err != nil || !utf8.ValidString(folder) || len(folder) > 160 || !strings.HasSuffix(folder, "{tmdb-42}") {
		t.Fatalf("invalid UTF-8 truncation %q %v", folder, err)
	}
}
