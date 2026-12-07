package main

import (
	"os"
	"path/filepath"
	"testing"
)

func writeOverrides(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "overrides.json")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadOverrides(t *testing.T) {
	if o, err := loadOverrides(filepath.Join(t.TempDir(), "none.json")); err != nil || o.count() != 0 {
		t.Fatalf("a missing file must be empty: %+v %v", o, err)
	}
	if o, err := loadOverrides(writeOverrides(t, " \n")); err != nil || o.count() != 0 {
		t.Fatalf("an empty file must be empty: %+v %v", o, err)
	}

	o, err := loadOverrides(writeOverrides(t, `{
		"1": {"name": "A", "telegram": "#Tag", "pawchive": "https://pawchive.pw/fanbox/user/1"},
		"2": {"telegram": ["x", "#y", ""], "pawchive": ""},
		"3": {"telegram": ""},
		"4": {"telegram": []},
		"5": {"name": "E", "pawchive": "patreon/2"},
		"6": {}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := o.Telegram["1"]; len(got) != 1 || got[0] != "Tag" {
		t.Errorf("1 telegram = %v", got)
	}
	if got := o.Telegram["2"]; len(got) != 2 || got[0] != "x" || got[1] != "y" {
		t.Errorf("2 telegram = %v", got)
	}
	for _, n := range []string{"3", "4"} { // given and empty: the author gets none
		if got, ok := o.Telegram[n]; !ok || len(got) != 0 {
			t.Errorf("%s telegram = %v %v", n, got, ok)
		}
	}
	for _, n := range []string{"5", "6"} { // not given: left to the automatic matching
		if _, ok := o.Telegram[n]; ok {
			t.Errorf("%s must have no telegram override", n)
		}
	}
	if _, ok := o.Pawchive["6"]; ok {
		t.Error("6 must have no pawchive override")
	}
	if p := o.Pawchive["1"]; p.None || p.Service != "fanbox" || p.ID != "1" {
		t.Errorf("1 pawchive = %+v", p)
	}
	if !o.Pawchive["2"].None {
		t.Errorf("2 pawchive = %+v", o.Pawchive["2"])
	}
	if p := o.Pawchive["5"]; p.Service != "patreon" || p.ID != "2" {
		t.Errorf("5 pawchive = %+v", p)
	}
	if _, ok := o.Pawchive["3"]; ok {
		t.Error("3 must have no pawchive override")
	}
	if o.count() != 4+3 { // telegram: 1 2 3 4, pawchive: 1 2 5
		t.Errorf("count = %d", o.count())
	}
}

func TestLoadOverridesRejectsMistakes(t *testing.T) {
	for name, content := range map[string]string{
		"unknown field":   `{"1": {"telegran": "x"}}`,
		"bad creator":     `{"1": {"pawchive": "nonsense"}}`,
		"old flat format": `{"1": "#tag"}`,
		"name as key":     `{"Some Author": {"pawchive": ""}}`,
		"url as key":      `{"https://www.pixiv.net/users/1": {"pawchive": ""}}`,
		"id twice":        `{"1": {}, " 1": {}}`,
		"not an object":   `[1]`,
		"broken json":     `{"A": `,
	} {
		if _, err := loadOverrides(writeOverrides(t, content)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

// The overrides that were in telegram_overrides.json were moved to overrides.json.
func TestRealOverridesFileLoads(t *testing.T) {
	o, err := loadOverrides(filepath.Join("config", "overrides.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Telegram) == 0 {
		t.Skip("no telegram overrides")
	}
	t.Logf("telegram=%d pawchive=%d", len(o.Telegram), len(o.Pawchive))
}

// The file written by -check-pawchive-icons carries "pixiv" and "check" for the reader; it must
// load as an overrides file as it is.
func TestLoadOverridesIconCheckFile(t *testing.T) {
	o, err := loadOverrides(writeOverrides(t, `{
		"123456": {
			"name": "Some Author",
			"pixiv": "https://www.pixiv.net/users/123456",
			"pawchive": "https://pawchive.pw/patreon/user/987654",
			"check": "icons match: hash distance 3/64, color difference 12/441"
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if p := o.Pawchive["123456"]; p.None || p.Service != "patreon" || p.ID != "987654" {
		t.Errorf("pawchive = %+v", p)
	}
}
