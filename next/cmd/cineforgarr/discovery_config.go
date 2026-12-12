package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/egress"
	"github.com/cineforgarr/cineforgarr/next/internal/feeds"
	"github.com/cineforgarr/cineforgarr/next/internal/tmdb"
)

// discoveryFile is the owner's read-only discovery configuration, named by
// CF_DISCOVERY_CONFIG. It connects real catalog providers to discovery
// (charts, streaming services, Curator, list previews and syncs) without
// enabling live acquisition: it cannot be combined with CF_LIVE_CONFIG, so
// what discovery adds is only ever acquired by the fixture flow, which never
// downloads anything, or not at all. Like the live file, it holds no
// secrets: each *_file names a separate owner-only file.
type discoveryFile struct {
	TMDBTokenFile     string `json:"tmdb_token_file"`
	TraktClientIDFile string `json:"trakt_client_id_file,omitempty"`
	MDBListKeyFile    string `json:"mdblist_api_key_file,omitempty"`
	SimklTrending     bool   `json:"simkl_trending,omitempty"`
}

// discoveryProviders are the clients built from a discovery file. The
// egress policy allows exactly the hosts of the configured providers.
type discoveryProviders struct {
	feeds   *feeds.Runtime
	catalog *tmdb.Catalog
	hosts   []string
}

func loadDiscoveryConfig(path string) (discoveryProviders, error) {
	raw, err := readPrivateFile(path, 4096)
	if err != nil {
		return discoveryProviders{}, fmt.Errorf("discovery configuration: %w", err)
	}
	var f discoveryFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil || dec.Decode(new(any)) != io.EOF {
		return discoveryProviders{}, errors.New("discovery configuration accepts only tmdb_token_file, trakt_client_id_file, mdblist_api_key_file and simkl_trending")
	}
	if f.TMDBTokenFile == "" {
		return discoveryProviders{}, errors.New("discovery configuration needs tmdb_token_file")
	}
	hosts := []egress.Host{{Name: "api.themoviedb.org", Port: 443}}
	if f.TraktClientIDFile != "" {
		hosts = append(hosts, egress.Host{Name: "api.trakt.tv", Port: 443})
	}
	if f.MDBListKeyFile != "" {
		hosts = append(hosts, egress.Host{Name: "api.mdblist.com", Port: 443})
	}
	if f.SimklTrending {
		hosts = append(hosts, egress.Host{Name: "data.simkl.in", Port: 443})
	}
	policy, err := egress.New(hosts)
	if err != nil {
		return discoveryProviders{}, err
	}
	// Secret contents never reach an error message.
	token, err := readSecret(f.TMDBTokenFile)
	if err != nil {
		return discoveryProviders{}, errors.New("could not read the private TMDB token file (absolute path, owner-only, one line)")
	}
	client, err := tmdb.New(tmdb.DefaultEndpoint, token, tmdb.Options{Client: policy.Client(15 * time.Second), MinInterval: 250 * time.Millisecond})
	if err != nil {
		return discoveryProviders{}, err
	}
	rt := &feeds.Runtime{TMDB: client}
	if f.TraktClientIDFile != "" {
		id, err := readSecret(f.TraktClientIDFile)
		if err != nil {
			return discoveryProviders{}, errors.New("could not read the private Trakt client ID file")
		}
		if rt.Trakt, err = feeds.NewTrakt(feeds.TraktEndpoint, id, policy.Client(15*time.Second)); err != nil {
			return discoveryProviders{}, fmt.Errorf("trakt: %w", err)
		}
	}
	if f.MDBListKeyFile != "" {
		key, err := readSecret(f.MDBListKeyFile)
		if err != nil {
			return discoveryProviders{}, errors.New("could not read the private MDBList API key file")
		}
		if rt.MDBList, err = feeds.NewMDBList(feeds.MDBListEndpoint, key, policy.Client(15*time.Second)); err != nil {
			return discoveryProviders{}, fmt.Errorf("mdblist: %w", err)
		}
	}
	if f.SimklTrending {
		if rt.Simkl, err = feeds.NewSimkl(feeds.SimklEndpoint, policy.Client(15*time.Second)); err != nil {
			return discoveryProviders{}, fmt.Errorf("simkl: %w", err)
		}
	}
	names := make([]string, 0, len(hosts))
	for _, h := range hosts {
		names = append(names, h.Name)
	}
	return discoveryProviders{feeds: rt, catalog: tmdb.NewCatalog(client), hosts: names}, nil
}
