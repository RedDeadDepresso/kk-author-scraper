package main

// Links pixiv artworks mentioned on kknow.cc to the Telegram channel that mirrors the forum's
// card requests, for lookup.json.
//
// Two separate steps:
//
// 1. runKknowArtworks (part of a normal run; -kknow-artworks-only runs just this) runs a forum search ("https://www.pixiv.net/artworks"
//    in the posts of one thread) with the client of kknow.go and opens every result post. The
//    pixiv artwork ids in each post are kept in cache/pixiv/kknow_artworks.json, so a rerun only
//    opens posts it has not read, and result pages are only read down to the newest post of the
//    previous run (-full reads everything again). This is the only step that needs the network.
// 2. Every lookup build (writeLookup) calls kknowTelegramExtra, which matches those posts to the
//    Telegram export (kknow_export.json, messages[].raw.message such as "p1850   92041", where
//    92041 is the kknow post id; the lowest message id wins when a post has several) and adds
//    telegram.posts[<artwork id>] = "<chat>/<message id>", i.e. https://t.me/<chat>/<message id>.
//    Artworks that already have a Telegram entry from telegram_pixiv.json keep it.
//    The same index also gives telegram.kknow = {chat, posts: {<kknow post id>: <message id>}},
//    which the extension uses to show a Telegram button on those posts on kknow.cc itself.
//    That part needs only the export, not the artwork cache.
//
// The kknow login cookie, if the forum wants one for searching, is read from KKNOW_COOKIE like
// in kknow.go.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
)

const (
	kknowTgSearchURL = "https://kknow.cc/search/?q=https%3A%2F%2Fwww.pixiv.net%2Fartworks&t=post&c[thread]=6&o=date"
	kknowTgChat      = "kknowcc"
)

var (
	// "p1850   92041" or "92041", on one of the first lines ("p457\n18278\nhttps://...").
	kknowTgLineRe = regexp.MustCompile(`^(?:p\d+\s+)?(\d{3,6})$`)
	// a post link written out in the message
	kknowTgPostLinkRe = regexp.MustCompile(`kknow\.cc/\S*?post-(\d+)|kk\.now\.cc/\S*?post-(\d+)`)
	// pixiv artwork links: /artworks/123, /en/artworks/123, member_illust.php?...illust_id=123
	kknowArtworkRes = []*regexp.Regexp{
		regexp.MustCompile(`pixiv\.net/(?:[a-z]{2}/)?artworks/(\d+)`),
		regexp.MustCompile(`pixiv\.net/member_illust\.php\?[^\s"'<>]*?illust_id=(\d+)`),
	}
)

type kknowTgMessages struct {
	Messages []struct {
		ID  int `json:"id"`
		Raw struct {
			Message string `json:"message"`
		} `json:"raw"`
	} `json:"messages"`
}

// kknowTgPostID returns the kknow post id a Telegram message is about ("" when it has none).
func kknowTgPostID(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r", ""), "\n")
	for i, l := range lines {
		if i >= 3 {
			break
		}
		if m := kknowTgLineRe.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			return m[1]
		}
	}
	if m := kknowTgPostLinkRe.FindStringSubmatch(text); m != nil {
		return m[1] + m[2]
	}
	return ""
}

// readKknowTgExport reads the Telegram export file.
func readKknowTgExport(path string) (*kknowTgMessages, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ex kknowTgMessages
	if err := json.Unmarshal(b, &ex); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &ex, nil
}

// loadKknowTgIndex reads the Telegram export: kknow post id -> lowest message id.
func loadKknowTgIndex(path string) (map[string]int, error) {
	ex, err := readKknowTgExport(path)
	if err != nil {
		return nil, err
	}
	idx := map[string]int{}
	for _, m := range ex.Messages {
		id := kknowTgPostID(m.Raw.Message)
		if id == "" || m.ID <= 0 {
			continue
		}
		if old, ok := idx[id]; !ok || m.ID < old {
			idx[id] = m.ID
		}
	}
	return idx, nil
}

// kknowPixivArtworks lists the pixiv artwork ids in a piece of text (links and text), also
// looking at the text with HTML entities and percent-escapes decoded.
func kknowPixivArtworks(src string) []string {
	texts := []string{src, html.UnescapeString(src)}
	if d, err := url.PathUnescape(texts[1]); err == nil {
		texts = append(texts, d)
	}
	seen := map[string]bool{}
	var ids []string
	for _, t := range texts {
		for _, re := range kknowArtworkRes {
			for _, m := range re.FindAllStringSubmatch(t, -1) {
				if !seen[m[1]] {
					seen[m[1]] = true
					ids = append(ids, m[1])
				}
			}
		}
	}
	return ids
}

// searchFiltered runs a new forum search the way the search form of the given result URL did:
// q = keywords, o = order, t = search type, every c[...] = a filter (c[thread]=6: one thread).
func (c *kknowClient) searchFiltered(ctx context.Context, rawURL string) (*goquery.Document, *url.URL, error) {
	site, query, order, err := parseKknowSearchURL(rawURL)
	if err != nil {
		return nil, nil, err
	}
	u, _ := url.Parse(strings.TrimSpace(rawURL))
	formDoc, _, err := c.do(ctx, http.MethodGet, site.String()+"/search/", nil)
	if err != nil {
		return nil, nil, fmt.Errorf("could not open the search form: %w", err)
	}
	token := strings.TrimSpace(formDoc.Find("html").AttrOr("data-csrf", ""))
	if token == "" {
		token = strings.TrimSpace(formDoc.Find(`input[name="_xfToken"]`).First().AttrOr("value", ""))
	}
	form := url.Values{"keywords": {query}, "order": {order}}
	if t := u.Query().Get("t"); t != "" {
		form.Set("search_type", t)
	}
	for k, v := range u.Query() {
		if strings.HasPrefix(k, "c[") && len(v) > 0 {
			form.Set(k, v[0])
		}
	}
	if token != "" {
		form.Set("_xfToken", token)
	}
	doc, final, err := c.do(ctx, http.MethodPost, site.String()+"/search/search", form)
	if err != nil {
		return nil, nil, fmt.Errorf("the search failed: %w", err)
	}
	return doc, final, nil
}

// kknowArtworkCache is cache/pixiv/kknow_artworks.json: kknow post id -> pixiv artwork ids.
type kknowArtworkCache struct {
	// NewestPost is the newest search result of the last complete run (see kknow.go): the next
	// run stops reading result pages there.
	NewestPost *kknowMarker        `json:"newest_post,omitempty"`
	Posts      map[string][]string `json:"posts"`
	// Thread is where the card sharing thread scrape stopped (kknowthread.go).
	Thread *kknowThreadState `json:"thread,omitempty"`
}

type kknowTgOptions struct {
	SearchURL string
	CachePath string
	MaxPages  int
	Delay     time.Duration
	Full      bool // read every result and every post again, ignoring the marker and the cache
}

func kknowPostNumber(key string) string { return strings.TrimPrefix(key, "post-") }

// runKknowArtworks searches the forum and stores the pixiv artwork ids of every result post in
// the cache. On an error the posts read so far are kept; run again to read the rest.
func runKknowArtworks(ctx context.Context, o kknowTgOptions) error {
	cache := &kknowArtworkCache{}
	if err := loadJSON(o.CachePath, cache); err != nil {
		return fmt.Errorf("loading %s: %w", o.CachePath, err)
	}
	if cache.Posts == nil {
		cache.Posts = map[string][]string{}
	}

	c := newKknowClient(o.Delay)
	log.Printf("kknow-artworks: searching %s", o.SearchURL)
	page, pageURL, err := c.searchFiltered(ctx, o.SearchURL)
	if err != nil {
		return err
	}
	marker := cache.NewestPost
	if o.Full {
		marker = nil
	}
	var (
		hits    []kknowHit
		newest  *kknowHit
		reached bool
		seen    = map[string]bool{}
	)
	for pageNo := 1; ; pageNo++ {
		ph := parseKknowHits(page, pageURL)
		if pageNo == 1 && len(ph) == 0 {
			return errors.New("the search returned no results (a login may be needed: see " + kknowCookieEnv + ")")
		}
		for i := range ph {
			h := ph[i]
			if newest == nil {
				newest = &ph[i]
			}
			if kknowReached(marker, h) {
				reached = true
				break
			}
			if !seen[h.Key] {
				seen[h.Key] = true
				hits = append(hits, h)
			}
		}
		if reached {
			break
		}
		next := nextKknowPage(page, pageURL)
		if next == "" {
			break
		}
		if pageNo >= o.MaxPages {
			log.Printf("kknow-artworks: page limit reached (%d); older posts are not looked at", o.MaxPages)
			break
		}
		if page, pageURL, err = c.do(ctx, http.MethodGet, next, nil); err != nil {
			return fmt.Errorf("could not load result page %d: %w", pageNo+1, err)
		}
	}
	log.Printf("kknow-artworks: %d new posts in the search result (reached the previous run's post: %v)", len(hits), reached)

	// Open every post that is not in the cache yet. A thread page holds many posts, so all of
	// them are cached from one request.
	opened, failed := 0, 0
	for _, h := range hits {
		if ctx.Err() != nil {
			break
		}
		if !o.Full && strings.HasPrefix(h.Key, "post-") {
			if _, ok := cache.Posts[kknowPostNumber(h.Key)]; ok {
				continue
			}
		}
		doc, _, err := c.do(ctx, http.MethodGet, h.URL, nil)
		if err != nil {
			log.Printf("kknow-artworks: could not read %s (%s): %v", h.Key, h.URL, err)
			failed++
			continue
		}
		opened++
		for _, p := range parseKknowPosts(doc) {
			cache.Posts[kknowPostNumber(p.Key)] = kknowPixivArtworks(strings.Join(p.Cands, "\n"))
		}
		if opened%25 == 0 { // keep the progress if the run is interrupted
			_ = saveJSON(o.CachePath, cache)
		}
	}
	// The marker only moves after a clean pass, so posts that could not be read are looked at
	// again next run.
	if failed == 0 && ctx.Err() == nil && newest != nil {
		cache.NewestPost = &kknowMarker{ID: newest.Key, URL: newest.URL, Time: newest.Time.Format(time.RFC3339)}
	}
	if err := saveJSON(o.CachePath, cache); err != nil {
		return fmt.Errorf("writing %s: %w", o.CachePath, err)
	}
	withArt := 0
	for _, arts := range cache.Posts {
		if len(arts) > 0 {
			withArt++
		}
	}
	log.Printf("kknow-artworks: %d posts opened, %d posts in the cache, %d of them with pixiv artworks", opened, len(cache.Posts), withArt)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if failed > 0 {
		return fmt.Errorf("%d posts could not be read; run again to retry them", failed)
	}
	return nil
}

// kknowTelegramPosts matches the cached kknow posts to the Telegram messages: pixiv artwork id
// -> lowest message id of the posts that mention it; noMessage counts the cached posts with
// artworks that have no message.
func kknowTelegramPosts(cache *kknowArtworkCache, idx map[string]int) (art map[string]int, noMessage int) {
	art = map[string]int{}
	for post, arts := range cache.Posts {
		if len(arts) == 0 {
			continue
		}
		msg, ok := idx[post]
		if !ok {
			noMessage++
			continue
		}
		for _, a := range arts {
			if old, ok := art[a]; !ok || msg < old {
				art[a] = msg
			}
		}
	}
	return art, noMessage
}

// addKknowTelegram adds telegram.posts[artwork] = "<chat>/<message id>"; an artwork that
// already has an entry keeps it.
func (l *Lookup) addKknowTelegram(chat string, art map[string]int) (added, kept int) {
	if len(art) == 0 {
		return 0, 0
	}
	if l.Telegram == nil {
		l.Telegram = &LookupTelegram{}
	}
	if l.Telegram.Posts == nil {
		l.Telegram.Posts = map[string]string{}
	}
	if l.Telegram.Users == nil {
		l.Telegram.Users = map[string]string{}
	}
	for a, msg := range art {
		if _, ok := l.Telegram.Posts[a]; ok {
			kept++
			continue
		}
		l.Telegram.Posts[a] = chat + "/" + strconv.Itoa(msg)
		added++
	}
	return added, kept
}

// addKknowPosts adds telegram.kknow: kknow post id -> message id of the public chat.
func (l *Lookup) addKknowPosts(chat string, idx map[string]int) int {
	if len(idx) == 0 || chat == "" {
		return 0
	}
	if l.Telegram == nil {
		l.Telegram = &LookupTelegram{Posts: map[string]string{}, Users: map[string]string{}}
	}
	if l.Telegram.Posts == nil {
		l.Telegram.Posts = map[string]string{}
	}
	if l.Telegram.Users == nil {
		l.Telegram.Users = map[string]string{}
	}
	posts := make(map[string]int, len(idx))
	for id, msg := range idx {
		posts[id] = msg
	}
	l.Telegram.KKnow = &LookupKknow{Chat: chat, Posts: posts}
	return len(posts)
}

// kknowTelegramExtra is the lookupExtra that adds the kknow posts and artworks to a lookup
// build. The files are read when it runs. A missing file is skipped (with a log line) when
// optional; a missing artwork cache only skips the pixiv artworks, not the kknow posts.
func kknowTelegramExtra(artworksPath, exportPath, chat string, optional bool) lookupExtra {
	return func(l *Lookup) error {
		if _, err := os.Stat(exportPath); errors.Is(err, os.ErrNotExist) && optional {
			log.Printf("lookup file: kknow telegram links skipped (%s not found)", exportPath)
			return nil
		}
		idx, err := loadKknowTgIndex(exportPath)
		if err != nil {
			return fmt.Errorf("reading the Telegram export: %w", err)
		}
		n := l.addKknowPosts(chat, idx)
		log.Printf("lookup file: kknow posts with a Telegram message: %d", n)

		if _, err := os.Stat(artworksPath); errors.Is(err, os.ErrNotExist) && optional {
			log.Printf("lookup file: kknow artwork links skipped (%s not found)", artworksPath)
			return nil
		}
		cache := &kknowArtworkCache{}
		if err := loadJSON(artworksPath, cache); err != nil {
			return fmt.Errorf("loading %s: %w", artworksPath, err)
		}
		art, noMessage := kknowTelegramPosts(cache, idx)
		added, kept := l.addKknowTelegram(chat, art)
		log.Printf("lookup file: kknow telegram links: %d artworks added, %d already had one; %d posts with artworks have no Telegram message", added, kept, noMessage)
		return nil
	}
}
