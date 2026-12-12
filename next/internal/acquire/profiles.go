package acquire

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/cineforgarr/cineforgarr/next/internal/release"
)

func (s *Store) SaveProfile(ctx context.Context, p release.Profile) error {
	if err := p.Validate(); err != nil {
		return err
	}
	encoded, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if len(encoded) > 8192 {
		return errors.New("quality profile exceeds storage bounds")
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO quality_profiles(profile_key,definition) VALUES(?,?)
		ON CONFLICT(profile_key) DO UPDATE SET definition=excluded.definition`, p.Key, string(encoded))
	return err
}

func (s *Store) Profile(ctx context.Context, key string) (release.Profile, error) {
	if !indexerKey.MatchString(key) {
		return release.Profile{}, errors.New("invalid quality profile key")
	}
	var definition string
	if err := s.db.QueryRowContext(ctx, `SELECT definition FROM quality_profiles WHERE profile_key=?`, key).Scan(&definition); err != nil {
		return release.Profile{}, err
	}
	var p release.Profile
	if err := json.Unmarshal([]byte(definition), &p); err != nil || p.Key != key {
		return release.Profile{}, errors.New("invalid stored quality profile")
	}
	if err := p.Validate(); err != nil {
		return release.Profile{}, err
	}
	return p, nil
}
