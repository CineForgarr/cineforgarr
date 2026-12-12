package operatorflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/cineforgarr/cineforgarr/next/internal/infrastructure"
	"github.com/cineforgarr/cineforgarr/next/internal/movies"
	"github.com/cineforgarr/cineforgarr/next/internal/physicalimport"
)

// PhysicalFixtures is an isolated operator acceptance path. It never
// resolves an external completed download, mutates the virtual catalog,
// or accepts a filesystem path or job identity over HTTP.
type PhysicalFixtures struct {
	mu      sync.Mutex
	manager *physicalimport.Manager
	source  *os.Root
	sets    []physicalSet
}

type physicalSet struct {
	key, label string
	items      []physicalimport.Plan
}

type PhysicalFixtureView struct {
	Key        string                `json:"key"`
	Label      string                `json:"label"`
	Backend    string                `json:"backend"`
	Policy     physicalimport.Policy `json:"policy"`
	Paths      []string              `json:"paths"`
	Published  int                   `json:"published"`
	Unverified int                   `json:"unverified"`
}

func OpenPhysicalFixtures(data string) (*PhysicalFixtures, error) {
	base := filepath.Join(data, "physical-fixture")
	src, dst := filepath.Join(base, "completed"), filepath.Join(base, "library")
	for _, dir := range []string{base, src, dst} {
		if err := privateDirectory(dir); err != nil {
			return nil, err
		}
	}
	source, err := os.OpenRoot(src)
	if err != nil {
		return nil, err
	}
	manager, err := physicalimport.Open(src, dst, uint64(infrastructure.LowDataDiskGiB)<<30)
	if err != nil {
		source.Close()
		return nil, err
	}
	folder, stem, err := (movies.Metadata{TMDBID: 900001, Title: "Fixture Forge Movie", ReleaseDate: "2024-02-01"}).LibraryName(movies.TitleYearTMDB, "")
	if err != nil {
		manager.Close()
		source.Close()
		return nil, err
	}
	return &PhysicalFixtures{manager: manager, source: source, sets: []physicalSet{
		{"movie-copy", "Synthetic physical movies", []physicalimport.Plan{
			fixturePlan("movie-one", "movie-library", filepath.Join("Movies", folder, stem+".mkv"), physicalimport.Copy),
		}},
		{"tv-hardlink", "Synthetic physical television", []physicalimport.Plan{
			fixturePlan("tv-episode-1", "tv-library", "TV/Fixture Forge Series/Season 01/Fixture Forge Series - S01E01.mkv", physicalimport.Hardlink),
			fixturePlan("tv-episodes-2-3", "tv-library", "TV/Fixture Forge Series/Season 01/Fixture Forge Series - S01E02-E03.mkv", physicalimport.Hardlink),
		}},
	}}, nil
}

func fixtureBytes(id string) []byte { return []byte("Synthetic completed local fixture: " + id + "\n") }

func fixturePlan(key, lib, path string, policy physicalimport.Policy) physicalimport.Plan {
	body := fixtureBytes(key)
	digest := sha256.Sum256(body)
	return physicalimport.Plan{ID: key, Library: lib, Backend: "fixture-local-completed", Receipt: lib + "-completed", Asset: key,
		Source: key + ".mkv", Destination: path, Policy: policy, Complete: true, Bytes: int64(len(body)), SHA256: hex.EncodeToString(digest[:])}
}

func (p *PhysicalFixtures) Close() error { return errors.Join(p.manager.Close(), p.source.Close()) }

func (p *PhysicalFixtures) Status(ctx context.Context) []PhysicalFixtureView {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]PhysicalFixtureView, 0, len(p.sets))
	for _, set := range p.sets {
		out = append(out, p.status(ctx, set))
	}
	return out
}

func (p *PhysicalFixtures) status(ctx context.Context, set physicalSet) PhysicalFixtureView {
	out := PhysicalFixtureView{Key: set.key, Label: set.label, Backend: set.items[0].Backend, Policy: set.items[0].Policy}
	for _, item := range set.items {
		out.Paths = append(out.Paths, item.Destination)
		if yes, err := p.manager.Confirmed(ctx, item); err != nil {
			out.Unverified++
		} else if yes {
			out.Published++
		}
	}
	return out
}

var ErrPhysicalFixture = errors.New("unknown physical fixture")

func (p *PhysicalFixtures) Run(ctx context.Context, key string) (PhysicalFixtureView, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, set := range p.sets {
		if set.key != key {
			continue
		}
		for _, item := range set.items {
			if err := ctx.Err(); err != nil {
				return PhysicalFixtureView{}, err
			}
			file, err := p.source.OpenFile(item.Source, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0400)
			switch {
			case err == nil:
				_, writeErr := file.Write(fixtureBytes(item.ID))
				if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
					return PhysicalFixtureView{}, err
				}
				dir, err := p.source.Open(".")
				if err != nil {
					return PhysicalFixtureView{}, err
				}
				if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
					return PhysicalFixtureView{}, err
				}
			case errors.Is(err, fs.ErrExist):
				// The importer must re-check any retained fixture against
				// independently specified completed file evidence.
			default:
				return PhysicalFixtureView{}, err
			}
			if err := p.manager.Import(ctx, item); err != nil {
				return PhysicalFixtureView{}, err
			}
		}
		return p.status(ctx, set), nil
	}
	return PhysicalFixtureView{}, ErrPhysicalFixture
}
