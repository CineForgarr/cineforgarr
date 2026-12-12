package discovery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func testFeed(key string, media Media) Feed {
	return Feed{Key: key, Kind: FeedTMDBTrending, Label: "Trending " + key, Media: media, Enabled: true,
		Params: FeedParams{Window: "week"}, MaxItems: 60, MaxPerDay: 2, MaxPerWeek: 6, Origin: "feed", CreatedAt: t0.UnixMilli()}
}

func TestSchemaV2MigratesToV3KeepingRulesAndApprovals(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "discovery.sqlite")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	rule := Rule{Key: "keep-me", Label: "Kept", Media: Movie, Enabled: true, Priority: 10, Sources: []string{"list:x"}, MaxPerDay: 1, MaxPerWeek: 2, Profile: "hd", Root: "fixture"}
	raw, _ := json.Marshal(rule)
	for _, stmt := range []string{schemaV1, schemaV2, `INSERT INTO settings(name,value) VALUES('goals','{"max_admissions_per_day":20}')`,
		fmt.Sprintf("INSERT INTO rules(rule_key,definition) VALUES('keep-me','%s')", raw),
		"INSERT INTO approvals(media,tmdb_id,at) VALUES('movie',42,1)", "PRAGMA user_version=2"} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := st.Rules(ctx)
	if err != nil || len(rules) != 1 || rules[0].Key != "keep-me" {
		t.Fatalf("rules after migration %+v err=%v", rules, err)
	}
	if fs, err := st.Feeds(ctx); err != nil || len(fs) != 0 {
		t.Fatalf("feeds %+v err=%v", fs, err)
	}
	var n int
	if err := st.db.QueryRow("SELECT count(*) FROM approvals").Scan(&n); err != nil || n != 1 {
		t.Fatalf("approvals %d err=%v", n, err)
	}
	// A newer schema than this build is refused rather than guessed at,
	// which is also how an older build treats this v3 database.
	if _, err := st.db.Exec("PRAGMA user_version=4"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if _, err := Open(ctx, path); err == nil || !strings.Contains(err.Error(), "newer than this build") {
		t.Fatalf("expected newer-schema refusal, got %v", err)
	}
}

func TestFeedSaveDeleteKeepsTitlesAndRequiresGeneratedRule(t *testing.T) {
	ctx := context.Background()
	r := setup(t)
	f := testFeed("trend", Movie)
	if err := r.store.SaveFeed(ctx, f, Rule{Key: "other"}); err == nil {
		t.Fatal("a feed saved with a foreign rule")
	}
	bad := f
	bad.MaxPerDay = 99
	if err := r.store.SaveFeed(ctx, bad, bad.Rule("hd", "fixture", 50)); err == nil {
		t.Fatal("unbounded feed accepted")
	}
	if err := r.store.SaveFeed(ctx, f, f.Rule("hd", "fixture", 50)); err != nil {
		t.Fatal(err)
	}
	if err := r.store.DeleteFeed(ctx, f.Key); err != nil {
		t.Fatal(err)
	}
	if err := r.store.DeleteFeed(ctx, f.Key); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("second delete err=%v", err)
	}
	rules, _ := r.store.Rules(ctx)
	for _, x := range rules {
		if x.Key == f.RuleKey() {
			t.Fatal("generated rule survived its feed")
		}
	}
}

// pagedSource serves n titles, 20 a page, and declares its own page bound.
type pagedSource struct {
	key   string
	ids   []int64
	limit int
	calls *int
}

func (p pagedSource) Key() string    { return p.key }
func (p pagedSource) PageLimit() int { return p.limit }
func (p pagedSource) Fetch(_ context.Context, page int) ([]Candidate, bool, error) {
	*p.calls++
	lo := page * 20
	if lo >= len(p.ids) {
		return nil, false, nil
	}
	hi := min(lo+20, len(p.ids))
	var out []Candidate
	for _, id := range p.ids[lo:hi] {
		out = append(out, movie(id, fmt.Sprintf("Title %d", id), 2024, 7.5))
	}
	return out, hi < len(p.ids), nil
}

func TestEngineDedupesFeedsWithProvenanceAndHonoursPageLimits(t *testing.T) {
	ctx := context.Background()
	var ids []int64
	for i := int64(1); i <= 120; i++ {
		ids = append(ids, i)
	}
	callsA, callsB := 0, 0
	a := pagedSource{key: "feed:a", ids: ids, limit: 6, calls: &callsA}                 // 120 titles, 6 pages
	b := pagedSource{key: "feed:b", ids: []int64{5, 6, 200}, limit: 50, calls: &callsB} // limit capped at MaxSourcePages
	r := setup(t, a, b)
	if err := r.store.SaveRule(ctx, Rule{Key: "src-a", Label: "A", Media: Movie, Enabled: true, Priority: 10, Sources: []string{"feed:a", "feed:b"},
		MaxPerDay: 3, MaxPerWeek: 5, Profile: "hd", Root: "fixture"}); err != nil {
		t.Fatal(err)
	}
	rep, err := r.engine.Run(ctx, true, t0)
	if err != nil {
		t.Fatal(err)
	}
	if callsA != 6 || callsB != 1 {
		t.Fatalf("page reads a=%d b=%d", callsA, callsB)
	}
	if rep.Unique != 121 {
		t.Fatalf("unique=%d", rep.Unique)
	}
	got := outcomes(rep)
	if len(got[5].Sources) != 2 || got[5].Sources[0].Source != "feed:a" || got[5].Sources[1].Source != "feed:b" {
		t.Fatalf("provenance for a title on two feeds: %+v", got[5].Sources)
	}
	if rep.Counts[WouldAdmit] != 3 {
		t.Fatalf("daily budget not applied: %+v", rep.Counts)
	}
}

func TestTitleLeavingAFeedIsNeverRemoved(t *testing.T) {
	ctx := context.Background()
	calls := 0
	src := &pagedSource{key: "feed:a", ids: []int64{31, 32}, limit: 1, calls: &calls}
	r := setup(t, src)
	if err := r.store.SaveRule(ctx, Rule{Key: "src-a", Label: "A", Media: Movie, Enabled: true, Priority: 10, Sources: []string{"feed:a"},
		MaxPerDay: 5, MaxPerWeek: 5, Profile: "hd", Root: "fixture"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.engine.Run(ctx, false, t0); err != nil {
		t.Fatal(err)
	}
	src.ids = []int64{33}
	r.engine.Sources = []Source{src}
	if _, err := r.engine.Run(ctx, false, t0.Add(25*60*60*1e9)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{31, 32, 33} {
		if present, _, err := r.lib.CatalogMembership(ctx, string(Movie), id); err != nil || !present {
			t.Fatalf("title %d present=%v err=%v", id, present, err)
		}
	}
}

func TestApplyPlanJournalsAndRollbackRespectsOperatorEdits(t *testing.T) {
	ctx := context.Background()
	r := setup(t)
	operator := testFeed("mine", Movie)
	if err := r.store.SaveFeed(ctx, operator, operator.Rule("hd", "fixture", 40)); err != nil {
		t.Fatal(err)
	}
	f1, f2 := testFeed("p-one", Movie), testFeed("p-two", Series)
	f1.Origin, f2.Origin = "preset:founder@1", "preset:founder@1"
	disabled := operator
	disabled.Enabled = false
	plan := Plan{Feeds: []Feed{f1, f2, disabled}, Rules: []Rule{f1.Rule("hd", "fixture", 20), f2.Rule("hd", "fixture", 21)},
		Goals: &Goals{MaxAdmitsPerDay: 8, MaxMovies: 400, MaxSeries: 60}}
	preview, err := r.store.PreviewPlan(ctx, plan)
	if err != nil || len(preview) != 6 {
		t.Fatalf("preview %d changes err=%v", len(preview), err)
	}
	if fs, _ := r.store.Feeds(ctx); len(fs) != 1 {
		t.Fatal("preview wrote state")
	}
	app, err := r.store.ApplyPlan(ctx, "founder", 1, plan, t0)
	if err != nil || len(app.Changes) != 6 {
		t.Fatalf("apply %+v err=%v", app, err)
	}
	// Applying the same plan again changes nothing.
	again, err := r.store.ApplyPlan(ctx, "founder", 1, plan, t0)
	if err != nil || len(again.Changes) != 0 {
		t.Fatalf("reapply %d changes err=%v", len(again.Changes), err)
	}
	// The operator then edits one preset feed's limits.
	edited := f2
	edited.MaxPerDay = 1
	if err := r.store.SaveFeed(ctx, edited, edited.Rule("hd", "fixture", 21)); err != nil {
		t.Fatal(err)
	}
	res, err := r.store.RollbackPreset(ctx, app.ID, t0)
	if err != nil {
		t.Fatal(err)
	}
	kept := map[string]bool{}
	for _, c := range res.Kept {
		kept[c.Type+":"+c.Key] = true
	}
	if !kept["feed:p-two"] || !kept["rule:src-p-two"] || len(res.Restored) != 4 {
		t.Fatalf("restored=%d kept=%v", len(res.Restored), kept)
	}
	fs, _ := r.store.Feeds(ctx)
	byKey := map[string]Feed{}
	for _, f := range fs {
		byKey[f.Key] = f
	}
	if _, ok := byKey["p-one"]; ok {
		t.Fatal("preset-created feed survived rollback")
	}
	if !byKey["mine"].Enabled {
		t.Fatal("operator feed was not re-enabled by rollback")
	}
	if byKey["p-two"].MaxPerDay != 1 {
		t.Fatal("operator edit was overwritten by rollback")
	}
	g, _ := r.store.Goals(ctx)
	if g.MaxAdmitsPerDay != 20 {
		t.Fatalf("goals not restored: %+v", g)
	}
	if _, err := r.store.RollbackPreset(ctx, app.ID, t0); !errors.Is(err, ErrAlreadyRolledBack) {
		t.Fatalf("second rollback err=%v", err)
	}
	hist, err := r.store.PresetApplications(ctx, 10)
	if err != nil || len(hist) != 2 || hist[1].RolledBackAt == 0 {
		t.Fatalf("history %+v err=%v", hist, err)
	}
}
