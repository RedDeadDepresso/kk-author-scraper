package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKknowTgPostID(t *testing.T) {
	for text, want := range map[string]string{
		"p1850   92041\nhttps://gofile.io/d/FQ2O888W": "92041",
		"p457\n18278\nhttps://gofile.io/d/VZAbSb":     "18278",
		"92041": "92041",
		"p343\noriginal post\nhttps://gofile.io/d/kwts": "",
		"see https://kknow.cc/threads/x.6/post-93807":   "93807",
		"": "",
	} {
		if got := kknowTgPostID(text); got != want {
			t.Errorf("kknowTgPostID(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestKknowTelegramIndexLowestMessage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "export.json")
	data := `{"messages":[
		{"id":30,"raw":{"message":"p9   500\nhttps://gofile.io/d/a"}},
		{"id":10,"raw":{"message":"p9   500\nhttps://gofile.io/d/b"}},
		{"id":20,"raw":{"message":"p9   500\nhttps://gofile.io/d/c"}},
		{"id":40,"raw":{"message":"p9   600"}},
		{"id":50,"raw":{"message":""}},
		{"id":60,"raw":{"message":"no post id https://www.pixiv.net/artworks/777"}},
		{"id":70,"raw":{"message":"two posts https://www.pixiv.net/artworks/888"}}]}`
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	cache := &kknowArtworkCache{Posts: map[string][]string{
		"700": {"777"},
		"801": {"888"}, "802": {"888"}, // an artwork in two posts: no match
	}}
	idx, byArt, err := kknowTelegramIndex(path, cache)
	if err != nil {
		t.Fatal(err)
	}
	if len(idx) != 3 || idx["500"] != 10 || idx["600"] != 40 || idx["700"] != 60 || byArt != 1 {
		t.Fatalf("index %v, %d by artwork", idx, byArt)
	}
}

func TestKknowPixivArtworks(t *testing.T) {
	got := kknowPixivArtworks("https://www.pixiv.net/artworks/111 and https://www.pixiv.net/en/artworks/222, https://www.pixiv.net/artworks/111 " +
		"https://www.pixiv.net/member_illust.php?mode=medium&amp;illust_id=333 https://www.pixiv.net/users/9")
	if len(got) != 3 || got[0] != "111" || got[1] != "222" || got[2] != "333" {
		t.Fatalf("artworks %v", got)
	}
}

func TestAddKknowTelegram(t *testing.T) {
	cache := &kknowArtworkCache{Posts: map[string][]string{
		"500": {"111", "222"},
		"501": {"111"}, // 111 is in two posts: the lowest message wins
		"502": {"333"}, // no Telegram message
		"503": {},
	}}
	idx := map[string]int{"500": 20, "501": 10}
	art, noMessage := kknowTelegramPosts(cache, idx)
	if noMessage != 1 || len(art) != 2 || art["111"] != 10 || art["222"] != 20 {
		t.Fatalf("art %v, noMessage %d", art, noMessage)
	}
	l := &Lookup{Telegram: &LookupTelegram{Posts: map[string]string{"222": "koikatunews/5"}}}
	added, kept := l.addKknowTelegram("kknowcc", art)
	if added != 1 || kept != 1 || l.Telegram.Posts["111"] != "kknowcc/10" || l.Telegram.Posts["222"] != "koikatunews/5" {
		t.Fatalf("posts %v (added %d, kept %d)", l.Telegram.Posts, added, kept)
	}
	if l.Telegram.Users == nil {
		t.Fatal("users map must not be nil")
	}
	empty := &Lookup{}
	if a, k := empty.addKknowTelegram("kknowcc", nil); a != 0 || k != 0 || empty.Telegram != nil {
		t.Fatal("nothing to add must leave Telegram nil")
	}
}

func TestAddKknowPosts(t *testing.T) {
	l := &Lookup{}
	if n := l.addKknowPosts("kknowcc", nil); n != 0 || l.Telegram != nil {
		t.Fatal("nothing to add must leave Telegram nil")
	}
	idx := map[string]int{"92041": 8467, "92031": 8466}
	if n := l.addKknowPosts("kknowcc", idx); n != 2 {
		t.Fatalf("added %d", n)
	}
	if l.Telegram == nil || l.Telegram.Posts == nil || l.Telegram.Users == nil {
		t.Fatal("maps must not be nil")
	}
	k := l.Telegram.KKnow
	if k == nil || k.Chat != "kknowcc" || k.Posts["92041"] != 8467 || k.Posts["92031"] != 8466 {
		t.Fatalf("kknow %+v", k)
	}
	b, err := json.Marshal(l)
	if err != nil || !strings.Contains(string(b), `"kknow":{"chat":"kknowcc","posts":{"92031":8466,"92041":8467}}`) {
		t.Fatalf("json %s (%v)", b, err)
	}
}
