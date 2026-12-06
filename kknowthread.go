package main

// Reads the kknow.cc card sharing thread page by page (oldest first) instead of running forum
// searches. Every post of the thread is parsed once for its pixiv artworks
// (pixiv accounts are not taken from kknow.cc any more):
//
//   - the pixiv artworks (pixiv.net/artworks/<id>), which go to cache/pixiv/kknow_artworks.json
//     (kknow post id -> artwork ids) for the Telegram links of lookup.json (kknowtg.go).
//
// Incremental: the page the previous run ended on is kept in kknow_artworks.json ("thread") and the next
// run starts one page before it (the last page may have been partial, and deleted posts shift
// posts to earlier pages). -full starts at page 1 again.
//
// The Telegram match (kknowTelegramIndex) first uses the post id the channel writes at the top
// of a message ("p1850   92041", see kknowtg.go). A message without a post id is matched through
// the pixiv artwork ids in its text, when they point to exactly one post of the thread.
//
// The KKNOW_COOKIE of kknow.go is used here too.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
)

const kknowThreadDefaultURL = "https://kknow.cc/threads/illusion-koikatu-card-sharing-request-thread-2-0-restart.6"

var kknowPageSuffixRe = regexp.MustCompile(`/page-\d+/?$`)

// kknowStorePost keeps the artworks of a post in the cache. A post without artworks is not
// stored (and dropped when an earlier run stored it as empty): the file only holds useful posts.
func kknowStorePost(cache *kknowArtworkCache, id string, arts []string) {
	if len(arts) == 0 {
		delete(cache.Posts, id)
		return
	}
	cache.Posts[id] = arts
}

// kknowThreadState is where the thread scrape stopped (part of cache/pixiv/kknow_artworks.json).
type kknowThreadState struct {
	URL        string `json:"url"`
	LastPage   int    `json:"last_page"`
	LastPostID int    `json:"last_post_id"`
	Posts      int    `json:"posts"` // posts with artworks in the cache
}

// kknowThreadPost is one post of a thread page.
type kknowThreadPost struct {
	ID        string // "93807"
	Author    string
	Time      time.Time
	Artworks  []string // pixiv artwork ids
	Candidate []string
}

// parseKknowThreadPosts reads the posts of a XenForo 2 thread page in page order.
func parseKknowThreadPosts(doc *goquery.Document) []kknowThreadPost {
	var out []kknowThreadPost
	doc.Find(`article.message--post[data-content^="post-"], article[data-content^="post-"]`).Each(func(_ int, art *goquery.Selection) {
		body := art.Find(".message-body .bbWrapper").First()
		if body.Length() == 0 {
			return
		}
		clone := body.Clone()
		// A reply to a request shares the card for the pixiv artwork of the quoted post, so the
		// links of a quote count. Quotes inside a quote are older replies of the chain: left out.
		clone.Find("blockquote blockquote").Remove()
		clone.Find("br").ReplaceWithHtml("\n")
		p := kknowThreadPost{
			ID:     kknowPostNumber(art.AttrOr("data-content", "")),
			Author: art.AttrOr("data-author", ""),
		}
		if t := art.Find(".message-attribution-main time[data-time]").First(); t.Length() > 0 {
			if secs, err := strconv.ParseInt(t.AttrOr("data-time", ""), 10, 64); err == nil {
				p.Time = time.Unix(secs, 0).UTC()
			}
		}
		clone.Find("a[href]").Each(func(_ int, a *goquery.Selection) {
			p.Candidate = append(p.Candidate, strings.TrimSpace(a.AttrOr("href", "")))
		})
		p.Candidate = append(p.Candidate, clone.Text())
		joined := strings.Join(p.Candidate, "\n")
		p.Artworks = kknowPixivArtworks(joined)
		if p.ID != "" {
			out = append(out, p)
		}
	})
	return out
}

// kknowThreadTotalPages reads the number of pages of the thread (0 when the page shows none).
func kknowThreadTotalPages(doc *goquery.Document) int {
	if v, ok := doc.Find("input.js-pageJumpPage").First().Attr("max"); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			return n
		}
	}
	best := 0
	doc.Find(".pageNav-main .pageNav-page a").Each(func(_ int, s *goquery.Selection) {
		if n, err := strconv.Atoi(strings.TrimSpace(s.Text())); err == nil && n > best {
			best = n
		}
	})
	return best
}

type kknowThreadOptions struct {
	ThreadURL     string
	ArtworksCache string
	MaxPages      int // 0 = all
	Delay         time.Duration
	Full          bool   // start at page 1 again
	SeedPath      string // posts.json of kknow-scraper: imported first when the thread has not been read yet
}

// kknowSeedFile is the posts.json of kknow-scraper.
type kknowSeedFile struct {
	ThreadURL  string `json:"thread_url"`
	LastPage   int    `json:"last_page"`
	LastPostID int    `json:"last_post_id"`
	Posts      []struct {
		ID      int    `json:"id"`
		Content string `json:"content"`
	} `json:"posts"`
}

// kknowSeedText drops the quote lines of a kknow-scraper post that belong to quotes inside a
// quote ("> > ..."): like in the live parse only the first level of quoting counts, the quoted
// request of a reply.
func kknowSeedText(content string) string {
	var keep []string
	for _, l := range strings.Split(content, "\n") {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, ">") && strings.HasPrefix(strings.TrimSpace(t[1:]), ">") {
			continue
		}
		keep = append(keep, l)
	}
	return strings.Join(keep, "\n")
}

// seedKknowThread imports a kknow-scraper posts.json: accounts and artworks of its posts, and
// the page it ended on, so the next scrape only reads the pages after it. Returns the number of
// posts imported.
func (a *App) seedKknowThread(path string, cache *kknowArtworkCache) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	var f kknowSeedFile
	if err := json.Unmarshal(b, &f); err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	base := kknowPageSuffixRe.ReplaceAllString(strings.TrimRight(f.ThreadURL, "/"), "")
	if cache.Thread == nil || cache.Thread.URL != base {
		cache.Thread = &kknowThreadState{URL: base}
	}
	for _, p := range f.Posts {
		id := strconv.Itoa(p.ID)
		text := kknowSeedText(p.Content)
		kknowStorePost(cache, id, kknowPixivArtworks(text))
	}
	st := cache.Thread
	st.LastPage = max(st.LastPage, f.LastPage)
	st.LastPostID = max(st.LastPostID, f.LastPostID)
	return len(f.Posts), nil
}

// runKknowThread scrapes the card sharing thread and keeps the artworks of every post in the
// artwork cache file (posts without artworks are not stored). On an error the progress made so far is
// kept (the page counter only moves over pages that were read).
func (a *App) runKknowThread(ctx context.Context, o kknowThreadOptions) error {
	base := kknowPageSuffixRe.ReplaceAllString(strings.TrimRight(strings.TrimSpace(o.ThreadURL), "/"), "")
	if u, err := url.Parse(base); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("not a valid thread URL: %q", o.ThreadURL)
	}
	cache := &kknowArtworkCache{}
	if err := loadJSON(o.ArtworksCache, cache); err != nil {
		return fmt.Errorf("loading %s: %w", o.ArtworksCache, err)
	}
	if cache.Posts == nil {
		cache.Posts = map[string][]string{}
	}
	if cache.Thread == nil || cache.Thread.URL != base {
		cache.Thread = &kknowThreadState{URL: base} // another thread: start over
	}
	st := cache.Thread

	if o.SeedPath != "" && st.LastPage == 0 {
		n, err := a.seedKknowThread(o.SeedPath, cache)
		if err != nil {
			return fmt.Errorf("seeding from %s: %w", o.SeedPath, err)
		}
		if cache.Thread.URL != base {
			return fmt.Errorf("%s belongs to %q, not %q", o.SeedPath, cache.Thread.URL, base)
		}
		st = cache.Thread
		log.Printf("kknow-thread: seeded %d posts from %s (last page %d)", n, o.SeedPath, st.LastPage)
	}

	start := 1
	if !o.Full && st.LastPage > 1 {
		start = st.LastPage - 1
	}
	log.Printf("kknow-thread: %s, starting at page %d", base, start)

	c := newKknowClient(o.Delay)
	total, pages, newPosts := 0, 0, 0
	var runErr error
	for page := start; total == 0 || page <= total; page++ {
		if ctx.Err() != nil {
			runErr = ctx.Err()
			break
		}
		if o.MaxPages > 0 && pages >= o.MaxPages {
			log.Printf("kknow-thread: page limit reached (%d); the rest follows next run", o.MaxPages)
			break
		}
		doc, _, err := c.do(ctx, "GET", fmt.Sprintf("%s/page-%d", base, page), nil)
		if err != nil {
			runErr = fmt.Errorf("thread page %d: %w", page, err)
			break
		}
		posts := parseKknowThreadPosts(doc)
		if len(posts) == 0 {
			// login wall, challenge page or a layout change: don't record anything
			runErr = fmt.Errorf("thread page %d has no posts (a login may be needed: see %s; or the layout changed)", page, kknowCookieEnv)
			break
		}
		if t := kknowThreadTotalPages(doc); t > 0 {
			total = max(total, t)
		} else if total == 0 {
			total = page
		}
		for _, p := range posts {
			if len(p.Artworks) > 0 {
				if _, ok := cache.Posts[p.ID]; !ok {
					newPosts++
				}
			}
			kknowStorePost(cache, p.ID, p.Artworks)
			if n, _ := strconv.Atoi(p.ID); n > st.LastPostID {
				st.LastPostID = n
			}
		}
		st.LastPage = page
		pages++
		log.Printf("kknow-thread: page %d/%d: %d posts", page, total, len(posts))
		if pages%25 == 0 { // keep the progress if the run is interrupted
			_ = saveJSON(o.ArtworksCache, cache)
		}
	}
	for id, arts := range cache.Posts { // empty entries left by earlier runs
		if len(arts) == 0 {
			delete(cache.Posts, id)
		}
	}
	st.Posts = len(cache.Posts)
	if err := saveJSON(o.ArtworksCache, cache); err != nil {
		return errors.Join(runErr, fmt.Errorf("writing %s: %w", o.ArtworksCache, err))
	}
	withArt := 0
	for _, arts := range cache.Posts {
		if len(arts) > 0 {
			withArt++
		}
	}
	log.Printf("kknow-thread: %d pages read, %d new posts with artworks; %d posts with artworks in the cache",
		pages, newPosts, withArt)
	return runErr
}

// ---------------------------------------------------------------------------
// Telegram matching
// ---------------------------------------------------------------------------

// kknowTelegramIndex matches the Telegram export to the posts of the thread: kknow post id ->
// lowest message id. A message is first matched by the post id written in it; when it has none,
// by its pixiv artwork ids, if all of them (that the thread knows) belong to one single post.
// byArtwork counts the messages matched the second way.
func kknowTelegramIndex(exportPath string, cache *kknowArtworkCache) (idx map[string]int, byArtwork int, err error) {
	ex, err := readKknowTgExport(exportPath)
	if err != nil {
		return nil, 0, err
	}
	idx = map[string]int{}
	set := func(post string, msg int) {
		if old, ok := idx[post]; !ok || msg < old {
			idx[post] = msg
		}
	}
	// artwork id -> posts of the thread that have it
	owner := map[string][]string{}
	if cache != nil {
		for post, arts := range cache.Posts {
			for _, art := range arts {
				owner[art] = append(owner[art], post)
			}
		}
	}
	for _, m := range ex.Messages {
		if m.ID <= 0 {
			continue
		}
		if id := kknowTgPostID(m.Raw.Message); id != "" {
			set(id, m.ID)
			continue
		}
		if len(owner) == 0 {
			continue
		}
		posts := map[string]bool{}
		for _, art := range kknowPixivArtworks(m.Raw.Message) {
			for _, p := range owner[art] {
				posts[p] = true
			}
		}
		if len(posts) == 1 {
			for p := range posts {
				set(p, m.ID)
			}
			byArtwork++
		}
	}
	return idx, byArtwork, nil
}

// kknowThreadReport says how well the thread and the channel line up.
func kknowThreadReport(cache *kknowArtworkCache, idx map[string]int) string {
	matched := 0
	var missing []string
	for post, arts := range cache.Posts {
		if len(arts) == 0 {
			continue
		}
		if _, ok := idx[post]; ok {
			matched++
		} else {
			missing = append(missing, post)
		}
	}
	sort.Strings(missing)
	if len(missing) > 5 {
		missing = missing[:5]
	}
	return fmt.Sprintf("%d thread posts with artworks have a Telegram message, %d have none (e.g. %s)",
		matched, len(cache.Posts)-matched, strings.Join(missing, ", "))
}

// kknowThreadExtra adds the Telegram links to the lookup file: the Telegram message of every
// thread post (also matched through the artwork ids, see kknowTelegramIndex).
func kknowThreadExtra(artworksPath, exportPath, chat string, optional bool) lookupExtra {
	return func(l *Lookup) error {
		if _, err := os.Stat(exportPath); errors.Is(err, os.ErrNotExist) && optional {
			log.Printf("lookup file: kknow telegram links skipped (%s not found)", exportPath)
			return nil
		}
		cache := &kknowArtworkCache{}
		if err := loadJSON(artworksPath, cache); err != nil {
			return fmt.Errorf("loading %s: %w", artworksPath, err)
		}
		idx, byArt, err := kknowTelegramIndex(exportPath, cache)
		if err != nil {
			return fmt.Errorf("reading the Telegram export: %w", err)
		}
		n := l.addKknowPosts(chat, idx)
		log.Printf("lookup file: kknow posts with a Telegram message: %d (%d matched through pixiv artworks)", n, byArt)
		art, noMessage := kknowTelegramPosts(cache, idx)
		added, kept := l.addKknowTelegram(chat, art)
		log.Printf("lookup file: kknow telegram links: %d artworks added, %d already had one; %d posts with artworks have no Telegram message", added, kept, noMessage)
		log.Printf("lookup file: %s", kknowThreadReport(cache, idx))
		return nil
	}
}
