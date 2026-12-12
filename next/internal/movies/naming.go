package movies

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

type NamingStyle string

const (
	TitleYear     NamingStyle = "title_year"
	TitleYearTMDB NamingStyle = "title_year_tmdb"
)

var editions = map[string]string{
	"directors-cut": "Director's Cut",
	"extended":      "Extended Edition",
	"theatrical":    "Theatrical Cut",
	"unrated":       "Unrated",
}

// LibraryName builds names, not paths. An edition must be supplied by the
// caller from trusted media or explicit intent, not automatically from a
// candidate title. No file moves or overwrites are implied by this plan.
func (m Metadata) LibraryName(style NamingStyle, edition string) (folder, stem string, err error) {
	m, err = m.Normalize()
	if err != nil || m.Year() == 0 {
		return "", "", ErrInvalidMetadata
	}
	title := strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>:"/\|?*`, r) || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, m.Title)
	title = strings.Trim(strings.Join(strings.Fields(title), " "), ". ")
	for len(title) > 125 {
		_, n := utf8.DecodeLastRuneInString(title)
		title = title[:len(title)-n]
	}
	title = strings.Trim(title, ". ")
	if title == "" {
		return "", "", ErrInvalidMetadata
	}
	folder = fmt.Sprintf("%s (%d)", title, m.Year())
	switch style {
	case TitleYear:
	case TitleYearTMDB:
		folder += fmt.Sprintf(" {tmdb-%d}", m.TMDBID)
	default:
		return "", "", errors.New("unknown movie naming style")
	}
	stem = folder
	if edition != "" {
		label, ok := editions[edition]
		if !ok {
			return "", "", errors.New("unknown movie edition")
		}
		stem += " [" + label + "]"
	}
	return folder, stem, nil
}
