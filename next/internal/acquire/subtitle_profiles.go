package acquire

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cineforgarr/cineforgarr/next/internal/subtitles"
)

var ErrSubtitleScope = errors.New("expected a valid root or one movie/series title")
var ErrSubtitleProfile = errors.New("invalid subtitle language profile")

func subtitleScope(root, media string, id int64) (string, error) {
	if root != "" && media == "" && id == 0 && ValidMigrationRoot(root) {
		return "root:" + root, nil
	}
	if root == "" && (media == "movie" || media == "series") && id > 0 && id <= 1<<31-1 {
		return fmt.Sprintf("%s:%d", media, id), nil
	}
	return "", ErrSubtitleScope
}

func (s *Store) SubtitleProfile(ctx context.Context, root, media string, id int64) (subtitles.Profile, error) {
	var p subtitles.Profile
	key, err := subtitleScope(root, media, id)
	if err != nil {
		return p, err
	}
	var raw string
	if err := s.db.QueryRowContext(ctx, "SELECT definition FROM subtitle_profiles WHERE scope=?", key).Scan(&raw); err != nil {
		return p, err
	}
	err = json.Unmarshal([]byte(raw), &p)
	return p, err
}

func (s *Store) EffectiveSubtitleProfile(ctx context.Context, root, media string, id int64) (subtitles.Profile, error) {
	p, err := s.SubtitleProfile(ctx, "", media, id)
	if errors.Is(err, sql.ErrNoRows) {
		p, err = s.SubtitleProfile(ctx, root, "", 0)
	}
	return p, err
}

func (s *Store) SetSubtitleProfile(ctx context.Context, root, media string, id int64, p subtitles.Profile) error {
	key, err := subtitleScope(root, media, id)
	if err != nil {
		return err
	}
	if _, err := p.Needs(subtitles.Inventory{}); err != nil {
		return ErrSubtitleProfile
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "INSERT INTO subtitle_profiles VALUES(?,?) ON CONFLICT(scope) DO UPDATE SET definition=excluded.definition", key, string(raw))
	return err
}
