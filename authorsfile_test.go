package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPixivAccountIDs(t *testing.T) {
	u := pixivAccountIDs([]string{
		"https://www.pixiv.net/users/6643505/artworks",
		"https://www.pixiv.net/en/users/12",
		"https://www.pixiv.net/member.php?id=34",
		"https://www.pixiv.net/artworks/148202067",
		"https://x.com/foo",
	})
	if len(u) != 3 { // the artwork link is not an account
		t.Fatalf("%v", u)
	}
}

func TestRealAuthorsFile(t *testing.T) {
	const path = "data/authors.json"
	if _, err := os.Stat(path); err != nil {
		t.Skip("no sample")
	}
	ix, err := loadAuthorsFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// authors seen on the sample koikatsucards page
	for _, n := range []string{"Decopong", "SolityL", "〇銭好", "朝暮", "審判", "Istia", "ひがし", "をりてぃす", "asgf", "Alucid", "sam"} {
		e, amb := ix.find(n)
		if e == nil {
			t.Logf("%-10s -> none (ambiguous=%v)", n, amb)
			continue
		}
		u := pixivAccountIDs(e.Links)
		t.Logf("%-10s -> %s users=%v", n, e.Name, u)
	}
	if e, _ := ix.find("alucid"); e == nil {
		t.Fatal("Alucid not found")
	} else if u := pixivAccountIDs(e.Links); len(u) != 1 || u[0] != "3986523" {
		t.Fatalf("%v", u)
	}
	// ambiguity stats
	amb, none := 0, 0
	for k, v := range ix.byName {
		if len(v) > 1 {
			amb++
			t.Logf("duplicate name key %q: %d entries", k, len(v))
		}
	}
	_ = none
	t.Logf("%d entries, %d duplicate primary names", ix.count, amb)
}

func TestCreatorHandles(t *testing.T) {
	got := creatorHandles([]string{
		"https://oct-nolazy.fanbox.cc/",
		"https://www.fanbox.cc/@Someone",
		"https://www.fanbox.cc/creator/1234",
		"https://www.patreon.com/a_fan",
		"https://www.patreon.com/cw/Abceefg",
		"https://www.patreon.com/c/arisaka190",
		"https://www.patreon.com/u32705220",
		"https://www.patreon.com/user?u=30902669",
		"https://www.patreon.com/Ravenant1/about",
		"https://patreon.com/izu914",
		"https://x.com/foo",
		"https://www.pixiv.net/users/1",
		"https://www.patreon.com/posts/12345",
	})
	want := []Handle{
		{"fanbox", false, "oct-nolazy"},
		{"fanbox", false, "someone"},
		{"fanbox", true, "1234"},
		{"patreon", false, "a_fan"},
		{"patreon", false, "abceefg"},
		{"patreon", false, "arisaka190"},
		{"patreon", true, "32705220"},
		{"patreon", true, "30902669"},
		{"patreon", false, "ravenant1"},
		{"patreon", false, "izu914"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: got %v want %v", i, got[i], want[i])
		}
	}
}

func TestAuthorsFileRoundTrip(t *testing.T) {
	rows := []AuthorRow{
		{Name: "<!>", Aliases: []string{"a&b"}, Series: []string{}, Links: AuthorLinks{
			Pixiv: "https://www.pixiv.net/users/12", Pawchive: "https://pawchive.pw/patreon/user/600"}},
		{Name: "Fan", Aliases: []string{}, Series: []string{}, Links: AuthorLinks{
			Pawchive: "https://pawchive.pw/fanbox/user/34"}},
	}
	path := filepath.Join(t.TempDir(), "authors.json")
	if err := saveJSONIndent(path, rows); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), "\n  {\n    \"name\": ") || !strings.Contains(string(b), `"<!>"`) || !strings.Contains(string(b), `"a&b"`) {
		t.Fatalf("expected indented, unescaped output:\n%s", b)
	}
	ix, err := loadAuthorsFile(path)
	if err != nil || ix.count != 2 {
		t.Fatalf("%v %+v", err, ix)
	}
	e := ix.entries[0] // a name without letters or digits cannot be looked up by name
	// the stored pawchive creator comes back as a creator link, so pawchive matching keeps working
	if e == nil || len(e.Links) != 2 {
		t.Fatalf("%+v", e)
	}
	if u := pixivAccountIDs(e.Links); len(u) != 1 || u[0] != "12" {
		t.Fatalf("%v", e.Links)
	}
	if h := creatorHandles(e.Links); len(h) != 1 || h[0] != (Handle{"patreon", true, "600"}) {
		t.Fatalf("%v", h)
	}
	if f, _ := ix.find("Fan"); f == nil || creatorHandles(f.Links)[0] != (Handle{"fanbox", true, "34"}) {
		t.Fatalf("%+v", f)
	}
}

// The committed data/authors.json must be exactly what the scraper itself would write,
// so a run without changes leaves no diff.
func TestDataAuthorsFileIsCanonical(t *testing.T) {
	const path = "data/authors.json"
	orig, err := os.ReadFile(path)
	if err != nil {
		t.Skip("no data/authors.json")
	}
	var rows []AuthorRow
	if err := json.Unmarshal(orig, &rows); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(t.TempDir(), "authors.json")
	if err := saveJSONIndent(tmp, rows); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(tmp); !bytes.Equal(orig, again) {
		t.Fatal("data/authors.json differs from the scraper's own output format")
	}
}

func TestFindAllKeepsDifferentPixivAccountsApart(t *testing.T) {
	ix := newAuthorIndex()
	a := &fileAuthor{Name: "Panda", Links: []string{"https://www.pixiv.net/users/118750980"}}
	b := &fileAuthor{Name: "panda", Links: []string{"https://www.pixiv.net/users/79750575"}}
	ix.add(a)
	ix.add(b)
	// the exact spelling decides which account the name belongs to
	if got := ix.findAll("Panda"); len(got) != 1 || got[0] != a {
		t.Fatalf("findAll(Panda) = %v, want only the 118750980 entry", got)
	}
	if got := ix.findAll("panda"); len(got) != 1 || got[0] != b {
		t.Fatalf("findAll(panda) = %v, want only the 79750575 entry", got)
	}
	// a caller that knows the account picks that entry
	if got := ix.findAllFor("PANDA", []string{"79750575"}); len(got) != 1 || got[0] != b {
		t.Fatalf("findAllFor(PANDA, 79750575) = %v, want only the 79750575 entry", got)
	}
}

func TestFindAllStillMergesEntriesOfOneAuthor(t *testing.T) {
	ix := newAuthorIndex()
	a := &fileAuthor{Name: "Mika", Links: []string{"https://www.pixiv.net/users/1"}}
	b := &fileAuthor{Name: "mika", Links: []string{"https://www.pixiv.net/users/1"}}
	c := &fileAuthor{Name: "MIKA"} // no pixiv account: nothing says it is another author
	ix.add(a)
	ix.add(b)
	ix.add(c)
	if got := ix.findAll("Mika"); len(got) != 3 {
		t.Fatalf("findAll(Mika) returned %d entries, want 3", len(got))
	}
}
func TestFindForAccount(t *testing.T) {
	ix := newAuthorIndex()
	renamed := &fileAuthor{Name: "NewName", Aliases: []string{"Old"}, Links: []string{"https://www.pixiv.net/users/1"}}
	other := &fileAuthor{Name: "Sam", Links: []string{"https://www.pixiv.net/users/2"}}
	bare := &fileAuthor{Name: "Bob"}
	for _, e := range []*fileAuthor{renamed, other, bare} {
		ix.add(e)
	}
	// the account decides, whatever the tag name is
	if got := ix.findForAccount("Unrelated", "1"); len(got) != 1 || got[0] != renamed {
		t.Fatalf("by account: %+v", got)
	}
	// a name match of another account is another author
	if got := ix.findForAccount("Sam", "3"); len(got) != 0 {
		t.Fatalf("other account merged: %+v", got)
	}
	// an entry without a pixiv account matches by name
	if got := ix.findForAccount("bob", "3"); len(got) != 1 || got[0] != bare {
		t.Fatalf("by name: %+v", got)
	}
	// account unknown: the name decides, as find does
	if got := ix.findForAccount("Sam", ""); len(got) != 1 || got[0] != other {
		t.Fatalf("no account: %+v", got)
	}
}
