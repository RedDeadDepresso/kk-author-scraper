package main

import (
	"path/filepath"
	"testing"
)

func idRow(name, pixiv, kc, bepis string) AuthorRow {
	r := AuthorRow{Name: name}
	if pixiv != "" {
		r.Links.Pixiv = pixivBase + "/users/" + pixiv
	}
	if kc != "" {
		r.Links.Koikatsucards = authorURL(kc)
	}
	if bepis != "" {
		r.Links.Bepis = bepisAuthorURL(bepis)
	}
	return r
}

func ids(rows []AuthorRow) []int {
	var out []int
	for _, r := range rows {
		out = append(out, r.ID)
	}
	return out
}

func TestAuthorIDsStayAcrossRuns(t *testing.T) {
	g := &idRegistry{Next: 1}
	rows := []AuthorRow{idRow("A", "1", "author-a", ""), idRow("B", "", "", "Bee"), idRow("C", "", "", "")}
	g.assign(rows)
	if got := ids(rows); got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("first run: %v", got)
	}

	// another order, a new name, a new pixiv link: same ids
	rows = []AuthorRow{idRow("C", "", "", ""), idRow("A renamed", "1", "author-a", "A"), idRow("B", "", "", "bee")}
	g.assign(rows)
	if got := ids(rows); got[0] != 3 || got[1] != 1 || got[2] != 2 {
		t.Fatalf("second run: %v", got)
	}

	// an author that gains an account is still found by its older anchor
	rows = []AuthorRow{idRow("B", "77", "", "Bee")}
	g.assign(rows)
	if rows[0].ID != 2 {
		t.Fatalf("gained account: %v", ids(rows))
	}
	rows = []AuthorRow{idRow("B", "77", "", "")}
	g.assign(rows)
	if rows[0].ID != 2 {
		t.Fatalf("lost bepis link: %v", ids(rows))
	}
}

func TestAuthorIDsAreNeverReused(t *testing.T) {
	g := &idRegistry{Next: 1}
	g.assign([]AuthorRow{idRow("A", "1", "", ""), idRow("B", "2", "", "")})
	rows := []AuthorRow{idRow("B", "2", "", ""), idRow("New", "3", "", "")}
	g.assign(rows)
	if got := ids(rows); got[0] != 2 || got[1] != 3 {
		t.Fatalf("%v", got)
	}
}

func TestAuthorIDsMergeAndSplit(t *testing.T) {
	g := &idRegistry{Next: 1}
	g.assign([]AuthorRow{idRow("A", "", "author-a", ""), idRow("Bee", "", "", "Bee")})
	// the bepis author turns out to be author A: one row, the strongest anchor decides
	rows := []AuthorRow{idRow("A", "", "author-a", "Bee")}
	g.assign(rows)
	if rows[0].ID != 1 || g.Merged[2] != 1 {
		t.Fatalf("merge: id=%d merged=%v", rows[0].ID, g.Merged)
	}
	if len(g.Authors) != 1 {
		t.Fatalf("merged id kept: %+v", g.Authors)
	}

	// two rows that claim one id: the first keeps it, the other gets a new one
	rows = []AuthorRow{idRow("A", "", "author-a", ""), idRow("A2", "", "", "Bee")}
	g.assign(rows)
	if rows[0].ID != 1 || rows[1].ID == 1 || rows[1].ID == 2 {
		t.Fatalf("split: %v", ids(rows))
	}
	// and the split holds on the next run
	rows2 := []AuthorRow{idRow("A2", "", "", "Bee"), idRow("A", "", "author-a", "")}
	g.assign(rows2)
	if rows2[0].ID != rows[1].ID || rows2[1].ID != 1 {
		t.Fatalf("split not stable: %v", ids(rows2))
	}
}

func TestAuthorIDRegistryFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "author_ids.json")
	a := &App{}
	rows := []AuthorRow{idRow("A", "1", "", ""), idRow("B", "2", "", "")}
	if err := a.assignAuthorIDs(rows, path); err != nil {
		t.Fatal(err)
	}
	rows = []AuthorRow{idRow("B", "2", "", ""), idRow("C", "3", "", "")}
	if err := a.assignAuthorIDs(rows, path); err != nil {
		t.Fatal(err)
	}
	if got := ids(rows); got[0] != 2 || got[1] != 3 {
		t.Fatalf("after reload: %v", got)
	}

	// no registry yet: the ids already in the previous authors.json are kept
	prev := idRow("Old", "9", "", "")
	prev.ID = 41
	a.fileIdx = newAuthorIndex()
	a.fileIdx.add(&fileAuthor{Name: prev.Name, Links: prev.accountLinks(), prev: &prev})
	fresh := []AuthorRow{idRow("Old renamed", "9", "", ""), idRow("Other", "10", "", "")}
	if err := a.assignAuthorIDs(fresh, filepath.Join(t.TempDir(), "author_ids.json")); err != nil {
		t.Fatal(err)
	}
	if got := ids(fresh); got[0] != 41 || got[1] != 42 {
		t.Fatalf("seed: %v", got)
	}
}
