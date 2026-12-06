package main

import (
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
)

const kknowThreadPage = `<html><body>
<input class="js-pageJumpPage" max="7">
<article class="message message--post" data-author="alice" data-content="post-101">
 <div class="message-attribution-main"><time data-time="1700000000"></time></div>
 <article class="message-body"><div class="bbWrapper">
  <blockquote class="bbCodeBlock--quote">https://www.pixiv.net/users/999</blockquote>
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
	if len(p.Artworks) != 1 || p.Artworks[0] != "777" {
		t.Errorf("artworks = %v, want [777]", p.Artworks)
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
