package acquire

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestIndexerConfigRejectsCredentialsAndUnsafeEndpointShapes(t *testing.T) {
	db, err := Open(bg, filepath.Join(t.TempDir(), "registry.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := IndexerConfig{Key: "fixture", Label: "Fixture", CredentialSlot: "secret-slot", DailyLimit: 2}
	for _, endpoint := range []string{
		"https://user:secret@fixture.invalid/api", "https://fixture.invalid/api?apikey=secret",
		"https://fixture.invalid/api?", "https://fixture.invalid/api#x", "https://:443/api",
		"https://fixture.invalid:99999/api", "http://127.fixture.invalid/api", "http://203.0.113.10/api", "http://[fe80::1%25en0]/api",
	} {
		cfg.Endpoint = endpoint
		if err := db.AddIndexer(bg, cfg); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("endpoint %q was accepted or echoed in error %v", endpoint, err)
		}
	}
	cfg.Endpoint = "http://127.0.0.1:8080/api"
	cfg.Enabled = true
	if err := db.AddIndexer(bg, cfg); err == nil {
		t.Fatal("config was initially armed")
	}
	cfg.Enabled = false
	if err := db.AddIndexer(bg, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := db.Indexer(bg, cfg.Key)
	if err != nil || !reflect.DeepEqual(got, cfg.withDefaults()) {
		t.Fatalf("stored config %+v (%v)", got, err)
	}
	body, err := json.Marshal(got)
	if err != nil || strings.Contains(string(body), "secret-slot") {
		t.Fatalf("public config exposed secret slot: %s (%v)", body, err)
	}
}
