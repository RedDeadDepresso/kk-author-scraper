package main

// What is left of the kknow.cc code: the HTTP client (cookie, delay, retries) used by the card
// sharing thread scrape (kknowthread.go). Pixiv accounts are no longer taken from kknow.cc. The
// rest of the file turns the pixiv accounts found in Telegram chats and by the pixiv search
// into profile reads (profile_links.go) and authors.json rows (addKknowAuthors).
//
// If the forum wants a login, put the Cookie header value of a logged in browser session in the
// KKNOW_COOKIE environment variable (it is only sent to kknow.cc).

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
)

const (
	kknowUserAgent   = "kk-author-scraper-kknow/1.0"
	kknowCookieEnv   = "KKNOW_COOKIE"
	kknowCookieHost  = "kknow.cc"
	kknowMaxBodySize = 16 << 20
)

// ---------------------------------------------------------------------------
// HTTP
// ---------------------------------------------------------------------------

type kknowClient struct {
	http   *http.Client
	delay  time.Duration
	cookie string
	last   time.Time
}

func newKknowClient(delay time.Duration) *kknowClient {
	jar, _ := cookiejar.New(nil)
	return &kknowClient{
		http:   &http.Client{Timeout: 45 * time.Second, Jar: jar},
		delay:  delay,
		cookie: strings.TrimSpace(os.Getenv(kknowCookieEnv)),
	}
}

func (c *kknowClient) cookieFor(u *url.URL) string {
	h := strings.ToLower(u.Hostname())
	if c.cookie != "" && (h == kknowCookieHost || strings.HasSuffix(h, "."+kknowCookieHost)) {
		return c.cookie
	}
	return ""
}

// wait spaces the requests out, so the forum isn't hammered.
func (c *kknowClient) wait(ctx context.Context) error {
	if !c.last.IsZero() {
		if d := c.delay - time.Since(c.last); d > 0 {
			select {
			case <-time.After(d):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	c.last = time.Now()
	return nil
}

// do sends a request (GET, or a form POST) with a few retries on rate limits and outages and
// returns the page and its final URL (after redirects).
func (c *kknowClient) do(ctx context.Context, method, rawURL string, form url.Values) (*goquery.Document, *url.URL, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(time.Duration(attempt*attempt) * 2 * time.Second):
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
		}
		if err := c.wait(ctx); err != nil {
			return nil, nil, err
		}
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("User-Agent", kknowUserAgent)
		req.Header.Set("Accept", "text/html,application/xhtml+xml")
		req.Header.Set("Accept-Language", "en")
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if ck := c.cookieFor(req.URL); ck != "" {
			req.Header.Set("Cookie", ck)
		}
		res, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			lastErr = err
			continue
		}
		data, rerr := io.ReadAll(io.LimitReader(res.Body, kknowMaxBodySize))
		res.Body.Close()
		if rerr != nil {
			lastErr = rerr
			continue
		}
		if res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500 {
			lastErr = fmt.Errorf("HTTP %d from %s", res.StatusCode, req.URL.Host)
			continue
		}
		if res.StatusCode != http.StatusOK {
			hint := ""
			if res.StatusCode == http.StatusForbidden {
				hint = " (blocked, or a login is needed: see " + kknowCookieEnv + ")"
			}
			return nil, nil, fmt.Errorf("HTTP %d for %s%s", res.StatusCode, req.URL.Redacted(), hint)
		}
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(data)))
		if err != nil {
			return nil, nil, err
		}
		return doc, res.Request.URL, nil
	}
	return nil, nil, fmt.Errorf("giving up on %s: %w", rawURL, lastErr)
}

// ---------------------------------------------------------------------------
// Scraping
// ---------------------------------------------------------------------------

// extraAccounts lists the pixiv accounts that have no koikatsucards author and come from outside
// the crawl: those found in Telegram chats (tgsource.go) and through the pixiv
// artwork search (pixivsearch.go).
func (a *App) extraAccounts() []string {
	set := map[string]bool{}
	if a.tgPixiv != nil {
		for id := range a.tgPixiv.PixivUsers {
			set[id] = true
		}
	}
	for _, id := range a.searchAccounts() {
		set[id] = true
	}
	ids := make([]string, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// addKknowAuthors adds an authors.json entry (named after the pixiv profile) for every account
// found in a Telegram chat or through the pixiv search whose profile was read and that has no entry yet, so that the authors file,
// pawchive, bepis and telegram matching treat it like the entries of the file. An account that
// is already in the file (by pixiv id) or that belongs to a koikatsucards author is skipped, and
// so is one whose profile is unavailable or has no name: it is tried again once its profile
// is read. An account whose profile name is the name or alias of a real entry that has no pixiv
// account yet is added to that entry instead of getting a second one. Returns how many accounts
// were added (to a new or an existing entry).
func (a *App) addKknowAuthors() int {
	ids := a.extraAccounts()
	if len(ids) == 0 {
		return 0
	}
	have := map[string]bool{}
	for id := range a.mapping.PixivUsers {
		have[id] = true
	}
	if a.fileIdx != nil {
		for _, e := range a.fileIdx.entries {
			users := pixivAccountIDs(e.Links)
			for _, id := range users {
				have[id] = true
			}
		}
	}
	added := 0
	for _, id := range ids {
		if have[id] {
			continue
		}
		pe, ok := a.profileCache[id]
		name := strings.TrimSpace(pe.Name)
		if !ok || !pe.Available || name == "" {
			continue
		}
		if a.fileIdx == nil {
			a.fileIdx = newAuthorIndex()
		}
		// a real entry with this name or alias and no pixiv account of its own is the same
		// author (its pixiv link was never written down): the account joins that entry instead
		// of becoming a second, same-named one. An ambiguous name, or an entry that already has
		// a pixiv account, may be another author, so those still get an entry of their own.
		if e, amb := a.fileIdx.find(name); e != nil && !amb && !e.synthetic {
			if users := pixivAccountIDs(e.Links); len(users) == 0 {
				e.Links = append(e.Links, pixivBase+"/users/"+id)
				have[id] = true
				added++
				a.storeKknowProfile(id, pe)
				continue
			}
		}
		a.fileIdx.add(&fileAuthor{Name: name, Links: []string{pixivBase + "/users/" + id}, synthetic: true})
		a.fileIdx.count++
		have[id] = true
		added++
		a.storeKknowProfile(id, pe)
	}
	return added
}

// storeKknowProfile keeps the links of a pixiv profile in the mapping, where they find the
// pawchive creator of the account.
func (a *App) storeKknowProfile(id string, pe ProfileEntry) {
	if !pe.Profile {
		return
	}
	if a.mapping.PixivProfiles == nil {
		a.mapping.PixivProfiles = map[string]*PixivProfile{}
	}
	pp := &PixivProfile{Links: pe.Links, CheckedAt: pe.CheckedAt}
	if pp.Links == nil {
		pp.Links = []ProfileLink{}
	}
	a.mapping.PixivProfiles[id] = pp
}
