package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/cineforgarr/cineforgarr/next/internal/autopilot"
	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/prefs"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
	"github.com/cineforgarr/cineforgarr/next/internal/storage"
)

// A configuration backup holds settings only. It is not a library, media or
// database backup: titles, files, history, accounts, sessions, indexer
// addresses and every credential stay out, so the file can be stored or
// shared without exposing secrets.
const (
	backupFormat = "cineforgarr-config"
	backupSchema = 2
)

// Backup sections, in the order they are restored.
var backupSections = []struct{ Key, Label string }{
	{"quality_profiles", "Quality profiles"},
	{"storage_destinations", "Storage destinations"},
	{"discovery_rules", "Discovery rules"},
	{"discovery_goals", "Library goals"},
	{"scheduler", "Scheduling and limits"},
	{"preferences", "Interface preferences"},
}

var backupExcludes = []string{
	"Movies, series, episodes and media files",
	"Download, import and activity history",
	"Accounts, passwords and sessions",
	"Indexer addresses and API keys, and all other credentials",
	"Media server and storage service connection details",
}

type ConfigBackup struct {
	Format       string                `json:"format"`
	Schema       int                   `json:"schema"`
	AppVersion   string                `json:"app_version,omitempty"`
	CreatedAt    time.Time             `json:"created_at"`
	Excludes     []string              `json:"excludes,omitempty"`
	Mode         *autopilot.Mode       `json:"mode,omitempty"`
	Profiles     []release.Profile     `json:"quality_profiles"`
	Destinations []storage.Destination `json:"storage_destinations,omitempty"`
	Rules        []discovery.Rule      `json:"discovery_rules,omitempty"`
	Goals        *discovery.Goals      `json:"discovery_goals,omitempty"`
	Policy       *scheduler.Policy     `json:"scheduler,omitempty"`
	Preferences  *prefs.Preferences    `json:"preferences,omitempty"`
}

type SectionPreview struct {
	Key     string   `json:"key"`
	Label   string   `json:"label"`
	Present bool     `json:"present"`
	Add     int      `json:"add"`
	Change  int      `json:"change"`
	Same    int      `json:"same"`
	Notes   []string `json:"notes"`
	// Problems block restoring this section.
	Problems []string `json:"problems"`
}

type RestorePreview struct {
	Compatible bool             `json:"compatible"`
	Problems   []string         `json:"problems"`
	Schema     int              `json:"schema"`
	AppVersion string           `json:"app_version,omitempty"`
	CreatedAt  time.Time        `json:"created_at"`
	Sections   []SectionPreview `json:"sections"`
	Notes      []string         `json:"notes"`
}

type RestoreResult struct {
	Applied map[string]int `json:"applied"`
	// Previous is the configuration as it was just before the restore, so
	// the operator can undo it by restoring this file.
	Previous ConfigBackup `json:"previous"`
}

func (s *Server) exportConfig(ctx context.Context) (ConfigBackup, error) {
	out := ConfigBackup{Format: backupFormat, Schema: backupSchema, AppVersion: s.Version, CreatedAt: s.now().UTC(), Excludes: backupExcludes}
	var err error
	if out.Profiles, err = s.Acquire.Profiles(ctx); err != nil {
		return out, err
	}
	policy, err := s.Scheduler.Policy(ctx)
	if err != nil {
		return out, err
	}
	out.Policy = &policy
	if s.Autopilot != nil {
		settings, err := s.Autopilot.Store.Settings(ctx)
		if err != nil {
			return out, err
		}
		out.Mode = &settings.Mode
	}
	if s.Discovery != nil {
		goals, err := s.Discovery.Goals(ctx)
		if err != nil {
			return out, err
		}
		out.Goals = &goals
		if out.Rules, err = s.Discovery.Rules(ctx); err != nil {
			return out, err
		}
	}
	if s.Storage != nil {
		if out.Destinations, err = s.Storage.List(); err != nil {
			return out, err
		}
	}
	if s.Prefs != nil {
		p, err := s.Prefs.Get()
		if err != nil {
			return out, err
		}
		out.Preferences = &p
	}
	return out, nil
}

// counts compares incoming keyed items with the current ones.
func counts[T any](in, cur []T, key func(T) string) (add, change, same int) {
	for _, x := range in {
		i := slices.IndexFunc(cur, func(c T) bool { return key(c) == key(x) })
		switch {
		case i < 0:
			add++
		case reflect.DeepEqual(cur[i], x):
			same++
		default:
			change++
		}
	}
	return
}

func one[T any](in *T, cur T) (add, change, same int) {
	if reflect.DeepEqual(*in, cur) {
		return 0, 0, 1
	}
	return 0, 1, 0
}

func (s *Server) previewRestore(ctx context.Context, b ConfigBackup) (RestorePreview, error) {
	p := RestorePreview{Compatible: true, Problems: []string{}, Schema: b.Schema, AppVersion: b.AppVersion, CreatedAt: b.CreatedAt,
		Notes: []string{
			"Restoring adds and updates settings. Nothing that is not in the file is deleted.",
			"The operating mode is never restored; change it with the mode switch after reviewing.",
			"Credentials are not in backups. Re-enter indexer API keys after moving to a new server.",
		}}
	switch {
	case b.Schema == 1 && b.Format == "":
		p.Notes = append(p.Notes, "This is an older backup (format 1). Only quality profiles, scheduling and library goals can be restored from it.")
	case b.Format != backupFormat:
		p.Compatible, p.Problems = false, append(p.Problems, "This file is not a Cineforgarr configuration backup.")
	case b.Schema < 1 || b.Schema > backupSchema:
		p.Compatible, p.Problems = false, append(p.Problems, fmt.Sprintf("This backup uses format %d, which this version cannot read (it reads up to %d). Update Cineforgarr first.", b.Schema, backupSchema))
	}
	if !p.Compatible {
		return p, nil
	}
	cur, err := s.exportConfig(ctx)
	if err != nil {
		return p, err
	}
	profileKeys := map[string]bool{}
	for _, x := range append(slices.Clone(cur.Profiles), b.Profiles...) {
		profileKeys[x.Key] = true
	}
	for _, sec := range backupSections {
		sp := SectionPreview{Key: sec.Key, Label: sec.Label, Notes: []string{}, Problems: []string{}}
		switch sec.Key {
		case "quality_profiles":
			sp.Present = len(b.Profiles) > 0
			for _, x := range b.Profiles {
				if err := x.Validate(); err != nil {
					sp.Problems = append(sp.Problems, fmt.Sprintf("Profile %q is not valid: %v", x.Key, err))
				}
			}
			sp.Add, sp.Change, sp.Same = counts(b.Profiles, cur.Profiles, func(x release.Profile) string { return x.Key })
		case "storage_destinations":
			sp.Present = len(b.Destinations) > 0
			if sp.Present && s.Storage == nil {
				sp.Problems = append(sp.Problems, "This server does not support storage destinations.")
			}
			if _, err := storage.PlanMerge(cur.Destinations, b.Destinations); err != nil {
				sp.Problems = append(sp.Problems, err.Error())
			}
			for _, x := range b.Destinations {
				x = x.Normalize()
				if x.Key == builtinDestination && s.virtualRuntime() && x.Root != s.acquisitionRoot() {
					sp.Problems = append(sp.Problems, "The built-in destination key is reserved for the primary root.")
				}
				if x.Validate() == nil && !s.rootServed(x.Root) {
					sp.Notes = append(sp.Notes, fmt.Sprintf("%q is not served by this server's storage, so it cannot receive new titles until that storage is connected.", x.Label))
				}
			}
			sp.Add, sp.Change, sp.Same = counts(b.Destinations, cur.Destinations, func(x storage.Destination) string { return x.Key })
		case "discovery_rules":
			sp.Present = len(b.Rules) > 0
			if sp.Present && s.Discovery == nil {
				sp.Problems = append(sp.Problems, "Discovery is not available on this server.")
			}
			for _, x := range b.Rules {
				if err := x.Validate(); err != nil {
					sp.Problems = append(sp.Problems, fmt.Sprintf("Rule %q is not valid: %v", x.Key, err))
				} else if !profileKeys[x.Profile] {
					sp.Problems = append(sp.Problems, fmt.Sprintf("Rule %q uses quality profile %q, which is neither here nor in the file.", x.Key, x.Profile))
				}
			}
			sp.Add, sp.Change, sp.Same = counts(b.Rules, cur.Rules, func(x discovery.Rule) string { return x.Key })
		case "discovery_goals":
			if sp.Present = b.Goals != nil; sp.Present {
				if err := b.Goals.Validate(); err != nil {
					sp.Problems = append(sp.Problems, "Library goals are out of range.")
				}
				if s.Discovery == nil {
					sp.Problems = append(sp.Problems, "Discovery is not available on this server.")
				} else {
					sp.Add, sp.Change, sp.Same = one(b.Goals, *cur.Goals)
				}
			}
		case "scheduler":
			if sp.Present = b.Policy != nil; sp.Present {
				if err := b.Policy.Validate(); err != nil {
					sp.Problems = append(sp.Problems, fmt.Sprintf("Scheduling settings are not valid: %v", err))
				}
				sp.Add, sp.Change, sp.Same = one(b.Policy, *cur.Policy)
			}
		case "preferences":
			if sp.Present = b.Preferences != nil; sp.Present {
				sp.Notes = append(sp.Notes, "Only Advanced mode is restored; Getting Started progress stays as it is.")
				if s.Prefs == nil {
					sp.Problems = append(sp.Problems, "This server does not store interface preferences.")
				} else if b.Preferences.Advanced == cur.Preferences.Advanced {
					sp.Same = 1
				} else {
					sp.Change = 1
				}
			}
		}
		p.Sections = append(p.Sections, sp)
	}
	if b.Mode != nil {
		p.Notes = append(p.Notes, fmt.Sprintf("The backup was made in %s mode (not restored).", modeName(*b.Mode)))
	}
	return p, nil
}

func modeName(m autopilot.Mode) string {
	switch m {
	case autopilot.Off:
		return "Manual"
	case autopilot.Assisted:
		return "Assisted"
	case autopilot.Autonomous:
		return "Autopilot"
	}
	return string(m)
}

func (s *Server) applyRestore(ctx context.Context, b ConfigBackup, sections []string) (map[string]int, error) {
	applied := map[string]int{}
	want := func(k string) bool { return slices.Contains(sections, k) }
	if want("quality_profiles") {
		for _, x := range b.Profiles {
			if err := s.Acquire.SaveProfile(ctx, x); err != nil {
				return applied, err
			}
			applied["quality_profiles"]++
		}
	}
	if want("storage_destinations") && len(b.Destinations) > 0 {
		n, err := s.Storage.Replace(b.Destinations)
		applied["storage_destinations"] = n
		if err != nil {
			return applied, err
		}
	}
	if want("discovery_rules") {
		for _, x := range b.Rules {
			if err := s.Discovery.SaveRule(ctx, x); err != nil {
				return applied, err
			}
			applied["discovery_rules"]++
		}
	}
	if want("discovery_goals") && b.Goals != nil {
		if err := s.Discovery.SetGoals(ctx, *b.Goals); err != nil {
			return applied, err
		}
		applied["discovery_goals"] = 1
	}
	if want("scheduler") && b.Policy != nil {
		if err := s.Scheduler.SetPolicy(ctx, *b.Policy); err != nil {
			return applied, err
		}
		applied["scheduler"] = 1
	}
	if want("preferences") && b.Preferences != nil {
		cur, err := s.Prefs.Get()
		if err != nil {
			return applied, err
		}
		cur.Advanced = b.Preferences.Advanced
		if err := s.Prefs.Set(cur); err != nil {
			return applied, err
		}
		applied["preferences"] = 1
	}
	return applied, nil
}

const maxBackupBody = 2 << 20

func (s *Server) backupRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/config/backup", func(w http.ResponseWriter, r *http.Request) {
		out, err := s.exportConfig(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		name := "cineforgarr-config-" + out.CreatedAt.Format("2006-01-02") + ".json"
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		writeJSON(w, http.StatusOK, out)
	})
	m.HandleFunc("POST /api/v1/config/restore/preview", func(w http.ResponseWriter, r *http.Request) {
		var b ConfigBackup
		if !decodeBackup(w, r, &b) {
			return
		}
		p, err := s.previewRestore(r.Context(), b)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, p)
	})
	m.HandleFunc("POST /api/v1/config/restore", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Backup   ConfigBackup `json:"backup"`
			Sections []string     `json:"sections"`
			Confirm  bool         `json:"confirm"`
		}
		if !decodeLimit(w, r, &body, maxBackupBody) {
			return
		}
		if !body.Confirm {
			s.fail(w, r, badRequest("confirm the restore after reviewing the preview"))
			return
		}
		if len(body.Sections) == 0 {
			s.fail(w, r, badRequest("choose at least one section to restore"))
			return
		}
		ctx := r.Context()
		p, err := s.previewRestore(ctx, body.Backup)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if !p.Compatible {
			writeError(w, http.StatusConflict, p.Problems[0])
			return
		}
		for _, k := range body.Sections {
			i := slices.IndexFunc(p.Sections, func(x SectionPreview) bool { return x.Key == k })
			switch {
			case i < 0:
				s.fail(w, r, badRequest("unknown backup section"))
				return
			case !p.Sections[i].Present:
				s.fail(w, r, badRequest(p.Sections[i].Label+" is not in this backup"))
				return
			case len(p.Sections[i].Problems) > 0:
				writeError(w, http.StatusConflict, p.Sections[i].Label+": "+p.Sections[i].Problems[0])
				return
			}
		}
		previous, err := s.exportConfig(ctx)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		applied, err := s.applyRestore(ctx, body.Backup, body.Sections)
		if err != nil {
			s.logf("config restore stopped after %v: %v", applied, err)
			writeError(w, http.StatusInternalServerError, "the restore stopped part way; nothing was deleted, and the previous settings are unchanged except those already applied")
			return
		}
		writeJSON(w, http.StatusOK, RestoreResult{Applied: applied, Previous: previous})
	})
}

// decodeBackup reads a backup leniently: unknown fields from a newer version
// are ignored here, and the schema check reports the incompatibility.
func decodeBackup(w http.ResponseWriter, r *http.Request, v *ConfigBackup) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBackupBody))
	if err := d.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "backup file is too large")
		} else {
			writeError(w, http.StatusBadRequest, "this file is not valid JSON")
		}
		return false
	}
	return true
}
