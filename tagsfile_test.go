package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func sampleTags() map[string]PixivTagsEntry {
	return map[string]PixivTagsEntry{
		"1": {Tags: []PixivTag{
			{Tag: "ブルーアーカイブ", Count: 12, Names: []string{"Blue Archive"}},
			{Tag: "x", Count: 4},
			{Tag: "odd", Count: 2, Names: []string{"B"}}, // differs from the table's "A"
		}, WithSession: true, CheckedAt: "2026-01-01T00:00:00Z"},
		"2": {Tags: []PixivTag{
			{Tag: "ブルーアーカイブ", Count: 3, Names: []string{"Blue Archive"}},
			{Tag: "x", Count: 1, Names: []string{"cross"}}, // translated here, not elsewhere
			{Tag: "odd", Count: 5, Names: []string{"A"}},
		}},
		"3": {Tags: []PixivTag{
			{Tag: "ブルーアーカイブ", Count: 1}, // untranslated although the table has names
			{Tag: "odd", Count: 7, Names: []string{"A"}},
			{Tag: "<&>", Count: 1},
		}},
		"4": {Tags: []PixivTag{}, Error: "not found", WithSession: true, CheckedAt: "t"},
	}
}

func TestTagsFileRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "tags.json")
	in := sampleTags()
	if err := saveTagsFile(path, in); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	s := string(b)
	// the translation of a tag is written once, in the table
	if n := strings.Count(s, "Blue Archive"); n != 1 {
		t.Errorf("Blue Archive written %d times, want 1:\n%s", n, s)
	}
	// "odd" is "A" for most uses; only the use with "B" carries its own names
	if !strings.Contains(s, `["odd",2,["B"]]`) || strings.Contains(s, `["odd",5,`) {
		t.Errorf("odd overrides wrong:\n%s", s)
	}
	// untranslated use of a tag that has names elsewhere: explicit empty override
	if !strings.Contains(s, `["ブルーアーカイブ",1,[]]`) {
		t.Errorf("empty override missing:\n%s", s)
	}
	var out map[string]PixivTagsEntry
	if err := loadTagsFile(path, &out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Errorf("round trip differs:\n in %+v\nout %+v", in, out)
	}
	// saving again gives the same bytes
	if err := saveTagsFile(path, out); err != nil {
		t.Fatal(err)
	}
	b2, _ := os.ReadFile(path)
	if string(b) != string(b2) {
		t.Errorf("second save differs")
	}
}

func TestTagsFileReadsOlderFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tags.json")
	old := `{
"1":{"tags":[{"tag":"ブルーアーカイブ","count":12,"names":["Blue Archive"]},{"tag":"x","count":4}],"with_session":true,"checked_at":"t"},
"2":{"tags":[],"error":"not found","with_session":false,"checked_at":"u"}
}
`
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	out := map[string]PixivTagsEntry{}
	if err := loadTagsFile(path, &out); err != nil {
		t.Fatal(err)
	}
	want := map[string]PixivTagsEntry{
		"1": {Tags: []PixivTag{{Tag: "ブルーアーカイブ", Count: 12, Names: []string{"Blue Archive"}}, {Tag: "x", Count: 4}}, WithSession: true, CheckedAt: "t"},
		"2": {Tags: []PixivTag{}, Error: "not found", CheckedAt: "u"},
	}
	if !reflect.DeepEqual(out, want) {
		t.Errorf("got %+v", out)
	}
}

func TestTagsFileMissingAndEmpty(t *testing.T) {
	dir := t.TempDir()
	var m map[string]PixivTagsEntry
	if err := loadTagsFile(filepath.Join(dir, "none.json"), &m); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "empty.json")
	os.WriteFile(p, nil, 0o644)
	if err := loadTagsFile(p, &m); err != nil {
		t.Fatal(err)
	}
	// an empty cache still writes a valid file
	if err := saveTagsFile(p, map[string]PixivTagsEntry{}); err != nil {
		t.Fatal(err)
	}
	var back map[string]PixivTagsEntry
	if err := loadTagsFile(p, &back); err != nil || len(back) != 0 {
		t.Fatalf("empty round trip: %v %v", back, err)
	}
}
