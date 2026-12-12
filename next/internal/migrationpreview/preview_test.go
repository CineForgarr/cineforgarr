package migrationpreview

import "testing"

func TestPreviewIsReadOnlyAndConservative(t *testing.T) {
	candidates := []Candidate{
		{TMDBID: 1, RelativePath: "Movie 1/media.mkv", SourceIdentity: "source-1", Generation: 1},
		{TMDBID: 2, RelativePath: "Movie 2/media.mkv", SourceIdentity: "source-2", Generation: 1},
		{TMDBID: 3, RelativePath: "Movie 3/media.mkv", SourceIdentity: "source-3", Generation: 1},
		{TMDBID: 4, RelativePath: "../outside.mkv", SourceIdentity: "source-4", Generation: 1},
	}
	existing := []Existing{{RelativePath: "Movie 1/media.mkv", SourceIdentity: "source-1", Managed: true}, {RelativePath: "Movie 2/media.mkv", SourceIdentity: "foreign", Managed: false}}
	rows, err := Preview("/tmp/library", candidates, existing)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 || rows[0].Decision != AlreadyManaged || rows[1].Decision != Conflict || rows[2].Decision != WouldImport || rows[3].Decision != Conflict {
		t.Fatalf("unexpected preview: %+v", rows)
	}
	for _, row := range rows {
		if row.FilesystemAction != "none" {
			t.Fatalf("preview proposed a write: %+v", row)
		}
	}
}

func TestPreviewDetectsDuplicatePathsAndNeverAdoptsUnknownSources(t *testing.T) {
	rows, err := Preview("/library", []Candidate{
		{TMDBID: 8, RelativePath: "A.mkv", SourceIdentity: "same", Generation: 1},
		{TMDBID: 9, RelativePath: "A.mkv", SourceIdentity: "other", Generation: 1},
		{TMDBID: 10, RelativePath: "B.mkv", SourceIdentity: "legacy", Generation: 1},
	}, []Existing{{RelativePath: "old.mkv", SourceIdentity: "legacy", Managed: false}})
	if err != nil {
		t.Fatal(err)
	}
	if rows[1].Decision != Conflict || rows[2].Decision != Conflict {
		t.Fatalf("unsafe adoption in preview: %+v", rows)
	}
}
