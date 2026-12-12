package api

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/cineforgarr/cineforgarr/next/internal/acquire"
	"github.com/cineforgarr/cineforgarr/next/internal/autopilot"
	"github.com/cineforgarr/cineforgarr/next/internal/discovery"
	"github.com/cineforgarr/cineforgarr/next/internal/feeds"
	"github.com/cineforgarr/cineforgarr/next/internal/health"
	"github.com/cineforgarr/cineforgarr/next/internal/indexers"
	"github.com/cineforgarr/cineforgarr/next/internal/infrastructure"
	"github.com/cineforgarr/cineforgarr/next/internal/insight"
	"github.com/cineforgarr/cineforgarr/next/internal/librarypreset"
	"github.com/cineforgarr/cineforgarr/next/internal/migrate"
	"github.com/cineforgarr/cineforgarr/next/internal/prefs"
	"github.com/cineforgarr/cineforgarr/next/internal/release"
	"github.com/cineforgarr/cineforgarr/next/internal/scheduler"
	"github.com/cineforgarr/cineforgarr/next/internal/storage"
	"github.com/cineforgarr/cineforgarr/next/internal/television"
)

// jsonFields lists the JSON names of t's exported fields, flattening
// embedded structs the way encoding/json does.
func jsonFields(t reflect.Type) []string {
	var out []string
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" || (!f.IsExported() && !f.Anonymous) {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" && f.Type.Kind() == reflect.Struct {
			out = append(out, jsonFields(f.Type)...)
			continue
		}
		if name == "" {
			name = f.Name
		}
		out = append(out, name)
	}
	return out
}

// interfaceBody returns the text of a TS interface including its bases.
func interfaceBody(t *testing.T, src, name string) string {
	t.Helper()
	re := regexp.MustCompile(`export interface ` + name + `(?: extends (\w+))? \{`)
	m := re.FindStringSubmatchIndex(src)
	if m == nil {
		t.Fatalf("web/src/api.ts has no interface %s", name)
	}
	depth, end := 0, m[1]-1
	for i := m[1] - 1; i < len(src); i++ {
		switch src[i] {
		case '{':
			depth++
		case '}':
			depth--
		}
		if depth == 0 {
			end = i
			break
		}
	}
	body := src[m[1]:end]
	if m[2] >= 0 {
		body += interfaceBody(t, src, src[m[2]:m[3]])
	}
	return body
}

func TestWebClientTypesMatchAPI(t *testing.T) {
	raw, err := os.ReadFile("../../web/src/api.ts")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	cases := map[string]any{
		"MovieSummary":         acquire.MovieSummary{},
		"MovieHistoryEvent":    acquire.MovieHistoryEvent{},
		"MovieDetail":          MovieDetail{},
		"Monitoring":           television.Monitoring{},
		"SeriesSummary":        acquire.SeriesSummary{},
		"EpisodeView":          acquire.EpisodeView{},
		"SeriesDetail":         acquire.SeriesDetail{},
		"IndexerCapabilities":  acquire.IndexerCapabilities{},
		"IndexerStats":         acquire.IndexerStats{},
		"Indexer":              IndexerView{},
		"IndexerInput":         IndexerInput{},
		"Diagnosis":            indexers.Diagnosis{},
		"Explanation":          scheduler.Explanation{},
		"Task":                 scheduler.Task{},
		"Conditions":           scheduler.Conditions{},
		"StorageIncident":      acquire.StorageIncident{},
		"Overview":             Overview{},
		"Policy":               scheduler.Policy{},
		"Budget":               scheduler.Budget{},
		"Window":               scheduler.Window{},
		"SyncReport":           scheduler.SyncReport{},
		"DiscoveryRule":        discovery.Rule{},
		"Goals":                discovery.Goals{},
		"Provenance":           discovery.Provenance{},
		"Decision":             discovery.Decision{},
		"SourceResult":         discovery.SourceResult{},
		"DiscoveryReport":      discovery.Report{},
		"ListInfo":             discovery.ListInfo{},
		"Exclusion":            discovery.Exclusion{},
		"Proposal":             discovery.Proposal{},
		"Progress":             autopilot.Progress{},
		"AutopilotAction":      autopilot.Action{},
		"AutopilotTick":        autopilot.Tick{},
		"AutopilotStatus":      autopilot.Status{},
		"PresetChange":         autopilot.Change{},
		"PresetView":           autopilot.PresetView{},
		"LibraryInsights":      insight.Report{},
		"LibraryInsightItem":   insight.Item{},
		"LibraryFinding":       insight.Finding{},
		"LibraryBucket":        insight.Bucket{},
		"MigrationRequest":     migrationRequest{},
		"MigrationPlan":        migrate.Plan{},
		"MigrationMapping":     migrate.Mapping{},
		"MigrationSeen":        migrate.Seen{},
		"MigrationRow":         migrate.Row{},
		"KingdomPlan":          autopilot.KingdomPlan{},
		"KingdomReview":        kingdomReviewView{},
		"KingdomStatus":        KingdomStatus{},
		"ResourceSnapshot":     infrastructure.Snapshot{},
		"ReferenceIntegration": infrastructure.Integration{},
		"InfrastructureStatus": InfrastructureStatus{},
		"DoctorFinding":        acquire.DoctorFinding{},
		"DoctorReport":         acquire.DoctorReport{},
		"Notice":               acquire.Notice{},
		"RoyalTotals":          acquire.RoyalTotals{},
		"AcquisitionEntry":     acquire.OperatorAcquisition{},
		"HealthIssue":          health.Issue{},
		"HealthAck":            health.Ack{},
		"HealthView":           health.View{},
		"CalendarEntry":        acquire.CalendarEntry{},
		"Option":               Option{},
		"CatalogStatus":        CatalogStatus{},
		"Options":              Options{},
		"CatalogResult":        CatalogResult{},
		"Preferences":          prefs.Preferences{},
		"SetupDraft":           prefs.Setup{},
		"ModeCheck":            ModeCheck{},
		"CustomFormat":         release.CustomFormat{},
		"FormatCondition":      release.FormatCondition{},
		// Interfaces that extend another (QualityPreset, StorageDestination)
		// are covered through their base types.
		"StorageDestinationInput": storage.Destination{},
		"ConfigBackup":            ConfigBackup{},
		"SectionPreview":          SectionPreview{},
		"RestorePreview":          RestorePreview{},
		"RestoreResult":           RestoreResult{},
		"FeedParams":              discovery.FeedParams{},
		"Feed":                    discovery.Feed{},
		"ProviderInfo":            feeds.ProviderInfo{},
		"FeedOptionView":          FeedOptionView{},
		"SourceCatalog":           SourceCatalog{},
		"ServiceToggle":           ServiceToggle{},
		"CollectionView":          CollectionView{},
		"SubscribeRequest":        SubscribeRequest{},
		"Candidate":               discovery.Candidate{},
		"ParsedList":              feeds.ParsedList{},
		"SourcePreview":           SourcePreview{},
		"SourceSettings":          SourceSettings{},
		"SourceView":              SourceView{},
		"PresetSeed":              librarypreset.Seed{},
		"LibraryPresetView":       LibraryPresetView{},
		"PresetChoices":           librarypreset.Choices{},
		"StateChange":             discovery.StateChange{},
		"LibraryPresetPreview":    LibraryPresetPreview{},
		"PresetApplication":       discovery.PresetApplication{},
		"LibraryPresetApplied":    LibraryPresetApplied{},
		"RollbackResult":          discovery.RollbackResult{},
	}
	for name, v := range cases {
		body := interfaceBody(t, src, name)
		for _, field := range jsonFields(reflect.TypeOf(v)) {
			if !regexp.MustCompile(`\b` + regexp.QuoteMeta(field) + `\??:`).MatchString(body) {
				t.Errorf("TS interface %s lacks field %q from Go", name, field)
			}
		}
	}
}
