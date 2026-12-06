package main

import (
	"sort"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
)

const kknowThreadPage = `<html><body>
<input class="js-pageJumpPage" max="7">
<article class="message message--post" data-author="alice" data-content="post-101">
 <div class="message-attribution-main"><time data-time="1700000000"></time></div>
 <article class="message-body"><div class="bbWrapper">
  <blockquote class="bbCodeBlock--quote">anyone have <a href="https://www.pixiv.net/en/artworks/555">this</a>?
   <blockquote class="bbCodeBlock--quote">https://www.pixiv.net/artworks/444</blockquote></blockquote>
  Thanks! <a href="https://www.pixiv.net/en/users/12345">artist</a><br>
  https://www.pixiv.net/artworks/777
 </div></article>
</article>
<article class="message message--post" data-author="bob" data-content="post-102">
 <article class="message-body"><div class="bbWrapper">no links</div></article>
</article>
</body></html>`

func TestParseKknowThreadPosts(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(kknowThreadPage))
	if err != nil {
		t.Fatal(err)
	}
	if n := kknowThreadTotalPages(doc); n != 7 {
		t.Errorf("total pages = %d, want 7", n)
	}
	posts := parseKknowThreadPosts(doc)
	if len(posts) != 2 {
		t.Fatalf("got %d posts, want 2", len(posts))
	}
	p := posts[0]
	if p.ID != "101" || p.Author != "alice" || p.Time.Unix() != 1700000000 {
		t.Errorf("post 1 = %+v", p)
	}
	// its own artwork and the one of the quoted request, not the one of the quote inside the quote
	got := append([]string(nil), p.Artworks...)
	sort.Strings(got)
	if strings.Join(got, ",") != "555,777" {
		t.Errorf("artworks = %v, want [555 777]", p.Artworks)
	}
	if len(posts[1].Artworks) != 0 {
		t.Errorf("post 2 should have no links: %+v", posts[1])
	}
}

func TestKknowThreadPageSuffix(t *testing.T) {
	got := kknowPageSuffixRe.ReplaceAllString(kknowThreadDefaultURL+"/page-12", "")
	if got != kknowThreadDefaultURL {
		t.Errorf("got %q", got)
	}
}

func TestKknowSeedTextKeepsFirstLevelQuote(t *testing.T) {
	in := "> a said (post 1):\n> https://www.pixiv.net/artworks/1\n> > b said:\n> > https://www.pixiv.net/artworks/2\nthanks"
	got := kknowSeedText(in)
	if !strings.Contains(got, "artworks/1") || strings.Contains(got, "artworks/2") || !strings.Contains(got, "thanks") {
		t.Errorf("got %q", got)
	}
}
