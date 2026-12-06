package main

import (
	"context"
	"testing"
)

func TestProfileAccountsFromTelegram(t *testing.T) {
	a := &App{mapping: &Mapping{}, tgPixiv: &tgExport{}}
	a.tgPixiv.init()
	a.tgPixiv.PixivUsers["900"] = &tgPixivUser{ID: "900"}
	a.mapping.init()
	a.mapping.PixivUsers["100"] = &PixivUser{ID: "100"}

	ids := a.profileAccounts()
	if len(ids) != 2 || ids[0] != "100" || ids[1] != "900" {
		t.Errorf("profile accounts = %v", ids)
	}
	if core := a.corePixivAccounts(); !core["100"] || core["900"] {
		t.Errorf("core = %v", core)
	}
}

func kknowTestApp(t *testing.T) *App {
	t.Helper()
	a := &App{
		mapping: &Mapping{},
		profileCache: map[string]ProfileEntry{
			"123": {Available: true, Name: "Foo", Profile: true, CheckedAt: "2026-11-01T00:00:00Z",
				Links: []ProfileLink{{URL: "https://www.patreon.com/foopatreon"}}},
			"124": {Available: false, Error: "not found", Profile: true},
			"125": {Available: true, Name: "Bar", Profile: true},
			"126": {Available: true, Name: "Baz", Profile: true},
		},
	}
	a.tgPixiv = &tgExport{}
	a.tgPixiv.init()
	for _, id := range []string{"123", "124", "125", "126"} { // 123 available and named, 124 unavailable, 125 already in the authors file, 126 belongs to a koikatsucards author
		a.tgPixiv.PixivUsers[id] = &tgPixivUser{ID: id}
	}
	a.mapping.init()
	a.mapping.PixivUsers["126"] = &PixivUser{ID: "126", URL: pixivBase + "/users/126"}
	a.fileIdx = newAuthorIndex()
	a.fileIdx.add(&fileAuthor{Name: "Someone", Links: []string{pixivBase + "/users/125"}})
	return a
}

func TestAddKknowAuthors(t *testing.T) {
	a := kknowTestApp(t)
	if n := a.addKknowAuthors(); n != 1 {
		t.Fatalf("added %d entries, want 1 (only account 123)", n)
	}
	if e, _ := a.fileIdx.find("foo"); e == nil || e.Name != "Foo" || len(e.Links) != 1 || e.Links[0] != pixivBase+"/users/123" {
		t.Errorf("entry = %+v", e)
	}
	if pp := a.mapping.PixivProfiles["123"]; pp == nil || len(pp.Links) != 1 {
		t.Errorf("profile not stored in the mapping: %+v", pp)
	}
	if a.mapping.PixivProfiles["124"] != nil || a.mapping.PixivProfiles["125"] != nil {
		t.Error("only added accounts get a profile in the mapping")
	}
	// running again adds nothing: the account has an entry now
	if n := a.addKknowAuthors(); n != 0 {
		t.Errorf("second run added %d", n)
	}
	// an author list that doesn't exist yet is created
	b := kknowTestApp(t)
	b.fileIdx = nil
	if n := b.addKknowAuthors(); n != 2 || b.fileIdx == nil || len(b.fileIdx.entries) != 2 {
		t.Errorf("without a file: added %d", n)
	}
}

func TestKknowAccountsBecomeAuthorRows(t *testing.T) {
	a := kknowTestApp(t)
	a.addKknowAuthors()
	a.pawIdx = buildIndex([]Creator{{ID: "123", Name: "Foo creator", PublicID: "foo", Service: "fanbox", Favorited: 7}})

	findRow := func(rows []AuthorRow, name string) *AuthorRow {
		for i := range rows {
			if rows[i].Name == name {
				return &rows[i]
			}
		}
		return nil
	}

	// no koikatsucards author, no bepis author: a row from the authors list entry
	rows := a.buildAuthorRows(context.Background(), nil, false)
	r := findRow(rows, "Foo")
	if r == nil {
		t.Fatalf("no row for Foo in %+v", rows)
	}
	if r.Links.Pixiv != pixivBase+"/users/123" || r.Links.Koikatsucards != "" {
		t.Errorf("links = %+v", r.Links)
	}
	if r.Links.Pawchive != "https://pawchive.pw/fanbox/user/123" || r.Favorited != 7 {
		t.Errorf("pawchive match (fanbox id == pixiv id) missing: %+v", r)
	}

	// a bepis author with the same name: one row with both, not two
	a.mapping.BepisAuthors["Foo"] = &BepisAuthor{Name: "Foo", URL: bepisAuthorURL("Foo"), CardCount: 4}
	rows = a.buildAuthorRows(context.Background(), nil, false)
	n := 0
	for _, row := range rows {
		if row.Name == "Foo" {
			n++
		}
	}
	r = findRow(rows, "Foo")
	if n != 1 || r == nil {
		t.Fatalf("expected one row for Foo, got %d", n)
	}
	if r.Links.Bepis != bepisAuthorURL("Foo") || r.Links.Pixiv != pixivBase+"/users/123" {
		t.Errorf("bepis/pixiv links = %+v", r.Links)
	}
	if r.Links.Pawchive != "https://pawchive.pw/fanbox/user/123" {
		t.Errorf("a row made from a bepis author must also get the pawchive match of its pixiv account: %+v", r.Links)
	}

	// telegram hashtags by name
	a.telegram = &telegramTags{byNorm: map[string]string{normName("Foo"): "Foo"}, order: []string{normName("Foo")}, overrides: map[string][]string{}}
	rows = a.buildAuthorRows(context.Background(), nil, false)
	if r = findRow(rows, "Foo"); r == nil || len(r.Telegram) != 1 || r.Telegram[0] != "#Foo" {
		t.Errorf("telegram = %+v", r)
	}
}
