package acquire

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// IndexerConfig describes a Newznab instance. CredentialSlot is a lookup
// identifier, never the credential itself. Enabled defaults to false.
type IndexerConfig struct {
	Key            string `json:"key"`
	Label          string `json:"label"`
	Endpoint       string `json:"endpoint"`
	CredentialSlot string `json:"-"`
	DailyLimit     int    `json:"daily_request_limit"`
	MinIntervalMS  int    `json:"minimum_interval_ms"`
	Enabled        bool   `json:"enabled"`
	// Priority 1 is searched first (default 25).
	Priority           int      `json:"priority"`
	MovieSearch        bool     `json:"movie_search"`
	TVSearch           bool     `json:"tv_search"`
	Categories         []string `json:"categories"`
	RateLimitCooldownS int      `json:"rate_limit_cooldown_seconds"`
	AuthCooldownS      int      `json:"authentication_cooldown_seconds"`
	// HourlyLimit caps requests in any rolling hour and DailyGrabLimit caps
	// NZB downloads per UTC day; 0 means no additional limit.
	HourlyLimit    int `json:"hourly_request_limit"`
	DailyGrabLimit int `json:"daily_grab_limit"`
}

func (c IndexerConfig) validate() error {
	if !indexerKey.MatchString(c.Key) || !indexerKey.MatchString(c.CredentialSlot) {
		return errors.New("invalid indexer or credential slot identifier")
	}
	if len(c.Label) == 0 || len(c.Label) > 120 || strings.IndexFunc(c.Label, unicode.IsControl) >= 0 {
		return errors.New("invalid indexer label")
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || len(c.Endpoint) > 512 || u.Hostname() == "" || u.Opaque != "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(c.Endpoint, "#") {
		return errors.New("invalid indexer endpoint")
	}
	if u.Scheme != "https" {
		// Plain HTTP only to a literal loopback, private (RFC 1918/ULA) or
		// tailnet (100.64.0.0/10) address. The egress allowlist must still
		// mark that host private_http before any request is made.
		addr, err := netip.ParseAddr(u.Hostname())
		addr = addr.Unmap()
		if u.Scheme != "http" || err != nil || addr.Zone() != "" ||
			!(addr.IsLoopback() || addr.IsPrivate() || netip.MustParsePrefix("100.64.0.0/10").Contains(addr)) {
			return errors.New("indexer endpoint must use HTTPS except for a literal loopback, private or tailnet address")
		}
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return errors.New("invalid indexer endpoint port")
		}
	}
	if c.DailyLimit < 1 || c.DailyLimit > 10_000 || c.MinIntervalMS < 0 || c.MinIntervalMS > 60_000 ||
		c.HourlyLimit < 0 || c.HourlyLimit > 10_000 || c.DailyGrabLimit < 0 || c.DailyGrabLimit > 10_000 {
		return errors.New("invalid indexer request policy")
	}
	if c.Priority < 1 || c.Priority > 100 || c.RateLimitCooldownS < 0 || c.RateLimitCooldownS > 86400 ||
		c.AuthCooldownS < 0 || c.AuthCooldownS > 86400 || len(c.Categories) > 40 {
		return errors.New("invalid indexer priority, cooldown or category policy")
	}
	for _, cat := range c.Categories {
		if n, err := strconv.Atoi(cat); err != nil || n < 1 || n > 999999 || strconv.Itoa(n) != cat {
			return errors.New("indexer categories must be numeric Newznab category IDs")
		}
	}
	return nil
}

// withDefaults fills management fields left zero by older callers.
func (c IndexerConfig) withDefaults() IndexerConfig {
	if c.Priority == 0 {
		c.Priority = 25
	}
	if !c.MovieSearch && !c.TVSearch {
		c.MovieSearch, c.TVSearch = true, true
	}
	if c.RateLimitCooldownS == 0 {
		c.RateLimitCooldownS = 900
	}
	if c.AuthCooldownS == 0 {
		c.AuthCooldownS = 3600
	}
	if c.Categories == nil {
		c.Categories = []string{}
	}
	return c
}

// AddIndexer never enables search by implication and never stores secrets.
// Enablement is a separate explicit configuration step.
func (s *Store) AddIndexer(ctx context.Context, c IndexerConfig) error {
	c.Label = strings.TrimSpace(c.Label)
	c = c.withDefaults()
	if err := c.validate(); err != nil {
		return err
	}
	if c.Enabled {
		return errors.New("register indexer before enabling")
	}
	cats, _ := json.Marshal(c.Categories)
	_, err := s.db.ExecContext(ctx, `INSERT INTO indexer_configs
		(indexer_key,label,endpoint,credential_slot,daily_limit,min_interval_ms,enabled,priority,movie_search,tv_search,categories,rate_limit_cooldown_s,auth_cooldown_s,
		hourly_limit,daily_grab_limit)
		VALUES(?,?,?,?,?,?,0,?,?,?,?,?,?,?,?)`,
		c.Key, c.Label, c.Endpoint, c.CredentialSlot, c.DailyLimit, c.MinIntervalMS, c.Priority, c.MovieSearch, c.TVSearch, string(cats),
		c.RateLimitCooldownS, c.AuthCooldownS, c.HourlyLimit, c.DailyGrabLimit)
	return err
}

// UpdateIndexer replaces non-secret configuration. Changing the endpoint
// disables the indexer so it must be re-tested and re-enabled explicitly.
func (s *Store) UpdateIndexer(ctx context.Context, c IndexerConfig) error {
	c.Label = strings.TrimSpace(c.Label)
	c = c.withDefaults()
	if err := c.validate(); err != nil {
		return err
	}
	cats, _ := json.Marshal(c.Categories)
	return s.tx(ctx, func(tx *sql.Tx) error {
		var endpoint string
		var enabled bool
		if err := tx.QueryRowContext(ctx, "SELECT endpoint,enabled FROM indexer_configs WHERE indexer_key=?", c.Key).Scan(&endpoint, &enabled); err != nil {
			return err
		}
		if endpoint != c.Endpoint {
			enabled = false
			if _, err := tx.ExecContext(ctx, "DELETE FROM indexer_capabilities WHERE indexer_key=?", c.Key); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE indexer_configs SET label=?,endpoint=?,credential_slot=?,daily_limit=?,min_interval_ms=?,
			enabled=?,priority=?,movie_search=?,tv_search=?,categories=?,rate_limit_cooldown_s=?,auth_cooldown_s=?,
			hourly_limit=?,daily_grab_limit=? WHERE indexer_key=?`,
			c.Label, c.Endpoint, c.CredentialSlot, c.DailyLimit, c.MinIntervalMS, enabled, c.Priority, c.MovieSearch, c.TVSearch,
			string(cats), c.RateLimitCooldownS, c.AuthCooldownS, c.HourlyLimit, c.DailyGrabLimit, c.Key)
		return err
	})
}

// RemoveIndexer deletes configuration and capabilities. Request history is
// retained for audit; the credential slot is left for the caller to delete.
func (s *Store) RemoveIndexer(ctx context.Context, key string) (string, error) {
	if !indexerKey.MatchString(key) {
		return "", errors.New("invalid indexer key")
	}
	var slot string
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, "SELECT credential_slot FROM indexer_configs WHERE indexer_key=?", key).Scan(&slot); err != nil {
			return err
		}
		for _, q := range []string{"DELETE FROM indexer_configs WHERE indexer_key=?", "DELETE FROM indexer_capabilities WHERE indexer_key=?",
			"DELETE FROM indexer_cooldowns WHERE indexer_key=?"} {
			if _, err := tx.ExecContext(ctx, q, key); err != nil {
				return err
			}
		}
		return nil
	})
	return slot, err
}

const indexerFields = `indexer_key,label,endpoint,credential_slot,daily_limit,min_interval_ms,enabled,priority,movie_search,tv_search,
	categories,rate_limit_cooldown_s,auth_cooldown_s,hourly_limit,daily_grab_limit`

func scanIndexer(row interface{ Scan(...any) error }) (IndexerConfig, error) {
	var c IndexerConfig
	var cats string
	if err := row.Scan(&c.Key, &c.Label, &c.Endpoint, &c.CredentialSlot, &c.DailyLimit, &c.MinIntervalMS, &c.Enabled, &c.Priority,
		&c.MovieSearch, &c.TVSearch, &cats, &c.RateLimitCooldownS, &c.AuthCooldownS, &c.HourlyLimit, &c.DailyGrabLimit); err != nil {
		return IndexerConfig{}, err
	}
	if err := json.Unmarshal([]byte(cats), &c.Categories); err != nil {
		return IndexerConfig{}, err
	}
	return c, c.validate()
}

// Indexers lists configurations ordered by priority then key.
func (s *Store) Indexers(ctx context.Context) ([]IndexerConfig, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+indexerFields+" FROM indexer_configs ORDER BY priority, indexer_key LIMIT 200")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []IndexerConfig
	for rows.Next() {
		c, err := scanIndexer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// IndexerCooldown returns the active cooldown end, or zero.
func (s *Store) IndexerCooldown(ctx context.Context, key string, now time.Time) (time.Time, error) {
	var until int64
	err := s.db.QueryRowContext(ctx, "SELECT coalesce((SELECT until_ms FROM indexer_cooldowns WHERE indexer_key=?),0)", key).Scan(&until)
	if err != nil || until <= now.UnixMilli() {
		return time.Time{}, err
	}
	return time.UnixMilli(until), nil
}

// ClearIndexerCooldown lets an operator retry after fixing credentials.
func (s *Store) ClearIndexerCooldown(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM indexer_cooldowns WHERE indexer_key=?", key)
	return err
}

type IndexerCapabilities struct {
	MovieSearch bool     `json:"movie_search"`
	MovieParams []string `json:"movie_params"`
	TVSearch    bool     `json:"tv_search"`
	TVParams    []string `json:"tv_params"`
	Categories  []string `json:"categories"`
	MaxResults  int      `json:"max_results"`
	ProbedAt    int64    `json:"probed_at"`
}

func (s *Store) RecordIndexerCapabilities(ctx context.Context, key string, c IndexerCapabilities, at time.Time) error {
	if len(c.Categories) > 500 || len(c.MovieParams) > 40 || len(c.TVParams) > 40 {
		return errors.New("capability document exceeds bounds")
	}
	c.ProbedAt = at.UnixMilli()
	raw, err := json.Marshal(c)
	if err != nil || len(raw) > 16384 {
		return errors.New("capability document exceeds bounds")
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO indexer_capabilities(indexer_key,probed_at,definition) VALUES(?,?,?)
		ON CONFLICT(indexer_key) DO UPDATE SET probed_at=excluded.probed_at,definition=excluded.definition`, key, at.UnixMilli(), string(raw))
	return err
}

func (s *Store) IndexerCapabilitiesFor(ctx context.Context, key string) (IndexerCapabilities, error) {
	var raw string
	if err := s.db.QueryRowContext(ctx, "SELECT definition FROM indexer_capabilities WHERE indexer_key=?", key).Scan(&raw); err != nil {
		return IndexerCapabilities{}, err
	}
	var c IndexerCapabilities
	err := json.Unmarshal([]byte(raw), &c)
	return c, err
}

func (s *Store) SetIndexerEnabled(ctx context.Context, key string, enabled bool) error {
	if !indexerKey.MatchString(key) {
		return errors.New("invalid indexer key")
	}
	row, err := s.db.ExecContext(ctx, "UPDATE indexer_configs SET enabled=? WHERE indexer_key=?", enabled, key)
	if err != nil {
		return err
	}
	n, err := row.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("indexer not registered")
	}
	return nil
}

func (s *Store) Indexer(ctx context.Context, key string) (IndexerConfig, error) {
	if !indexerKey.MatchString(key) {
		return IndexerConfig{}, errors.New("invalid indexer key")
	}
	return scanIndexer(s.db.QueryRowContext(ctx, "SELECT "+indexerFields+" FROM indexer_configs WHERE indexer_key=?", key))
}
