package main

import (
	"context"
	"os"
	"testing"
)

func newTestApp(t *testing.T) *App {
	t.Helper()
	m := &Mapping{}
	m.init()
	a := &App{ // http is nil on purpose: any real request would panic
		mapping:     m,
		authorCache: map[string]TagEntry{},
		pixivCache:  map[string]PixivEntry{},
	}
	if _, err := os.Stat("data/authors.json"); err == nil {
		a.fileIdx, _ = loadAuthorsFile("data/authors.json")
	}
	return a
}

func TestProcessTakesAccountFromPixivPost(t *testing.T) {
	a := newTestApp(t)
	a.fileIdx = nil
	a.authorCache["solityl"] = TagEntry{Found: true, Slug: "author-solityl", Name: "SolityL"}
	// the API result of the first post is already cached, so no network is needed
	a.pixivCache["1"] = PixivEntry{Available: true, UserID: "999", UserName: "Orites", WithSession: true}

	// an account that an earlier run took from authors.json is replaced by the post owner's
	a.mapping.Authors["author-solityl"] = &Author{Name: "SolityL", Slug: "author-solityl", KoikatsuURL: authorURL("author-solityl")}
	a.mapping.linkPixiv("author-solityl", "111", "", "authors.json")

	ctx := context.Background()
	if err := a.process(ctx, Card{PixivID: "1", Author: "SolityL"}); err != nil {
		t.Fatal(err)
	}
	au := a.mapping.Authors["author-solityl"]
	if len(au.PixivUserIDs) != 1 || au.PixivUserIDs[0] != "999" {
		t.Fatalf("account not taken from the post: %+v", au)
	}
	if a.mapping.PixivUsers["111"] != nil {
		t.Errorf("stale authors.json account kept: %+v", a.mapping.PixivUsers["111"])
	}
	pu := a.mapping.PixivUsers["999"]
	if pu == nil || pu.Sources[0] != "pixiv_api" || pu.Name != "Orites" || pu.AuthorSlugs[0] != "author-solityl" {
		t.Fatalf("%+v", pu)
	}

	// a second post of the same author needs no request (http is nil: it would panic)
	if err := a.process(ctx, Card{PixivID: "2", Author: "SolityL"}); err != nil {
		t.Fatal(err)
	}
	if p := a.mapping.Posts["2"]; p.PixivUserID != "999" {
		t.Fatalf("account not reused: %+v", p)
	}
}

func TestProcessWork(t *testing.T) {
	a := newTestApp(t)
	a.authorCache["solityl"] = TagEntry{Found: true, Slug: "author-solityl", Name: "SolityL"}
	a.pixivCache["1"] = PixivEntry{Available: true, UserID: "9", WithSession: true}
	a.fileIdx = nil

	if err := a.process(context.Background(), Card{PixivID: "1", Author: "SolityL", Work: "Azur Lane"}); err != nil {
		t.Fatal(err)
	}
	if p := a.mapping.Posts["1"]; p.WorkName != "Azur Lane" {
		t.Fatalf("%+v", p)
	}
}
