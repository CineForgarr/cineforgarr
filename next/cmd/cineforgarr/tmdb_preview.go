package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/egress"
	"github.com/cineforgarr/cineforgarr/next/internal/tmdb"
)

// The demo config is separate from the live acquisition config. It cannot
// change metadata used for catalog adds, discovery, indexers or acquisition.
func loadMetadataPreview(path string) (*tmdb.Catalog, error) {
	raw, err := readPrivateFile(path, 4096)
	if err != nil {
		return nil, errors.New("could not read the private TMDB preview config")
	}
	var cfg struct {
		TokenFile string `json:"token_file"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&cfg); err != nil || d.Decode(new(any)) != io.EOF {
		return nil, errors.New("TMDB preview config accepts only token_file")
	}
	token, err := readSecret(cfg.TokenFile)
	if err != nil {
		return nil, errors.New("could not read the private TMDB preview token")
	}
	policy, err := egress.New([]egress.Host{{Name: "api.themoviedb.org", Port: 443}})
	if err != nil {
		return nil, err
	}
	client, err := tmdb.New(tmdb.DefaultEndpoint, token, tmdb.Options{Client: policy.Client(8 * time.Second), MinInterval: 250 * time.Millisecond})
	if err != nil {
		return nil, err
	}
	return tmdb.NewCatalog(client), nil
}
