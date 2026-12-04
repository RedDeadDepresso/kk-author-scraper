package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// pixiv artwork search: /ajax/search/artworks/<tag>
//
// A search of pixiv for the koikatsu tag, oldest first, lists 60 artworks per page and every
// artwork names its author. Authors that are not known yet (not in the mapping, in
// authors.json, found on kknow.cc / Telegram, or found by an earlier run of this step) are
// remembered in cache/pixiv/search.json. extraAccounts then hands them to the same path as
// the other outside accounts: their profile is read (runPixivLinks) and addKknowAuthors turns
// them into rows of authors.json.
//
// Pixiv only serves the first 1000 pages (60000 artworks) of a search, so the search is cut
// into date windows (scd / ecd, e.g. one year each) that are read one after the other. The
// state is the window being read and its last full page:
//
//   - Page is the last page that was read and was not the end of the window. The next run
//     starts at that page again (deleted works shift the pages) and the same window.
//   - The end of a window is an empty page, or the last page pixiv announces: the response
//     says how many artworks the window has (total), so it has ceil(total / 60) pages. A short
//     page in the middle (pixiv may leave out works it hides after paging) is not the end.
//     Only when a response has no total does a page with fewer than 60 artworks count as
//     the end.
//   - A closed window that has ended is done and the next one starts the day after it. The
//     open window (To == "", the one that reaches today) is never done: the next run reads it
//     again from its saved page, which is how artworks that were posted since are found.
//   - An end that comes with an empty or tiny page is not believed on its own: pixiv has been
//     seen answering with empty pages, which would make a whole year look finished. Such a
//     page is checked against the canary, the closed window with the most artworks seen so far.
//     If the canary does not answer as before either, pixiv is throttling: the step waits,
//     tries again, and when that fails stops without moving on, so the next run retries it.
//   - A window of more than 60000 artworks hits the page limit. It then starts again at the
//     date of the last artwork read (that day is read twice, which costs nothing), so no
//     artwork is lost.
// ---------------------------------------------------------------------------

const (
	// pixivSearchDefaultURL is the search that is read; only p, scd and ecd are changed.
	pixivSearchDefaultURL = pixivBase + "/ajax/search/artworks/%E3%82%B3%E3%82%A4%E3%82%AB%E3%83%84?order=date&mode=all&p=1&ai_type=0&csw=0&s_mode=s_tag&ratio=&lang=en"
	pixivSearchPageSize   = 60
	searchDateLayout      = "2006-01-02"
)

// SearchFound is an account that was found through the search and was not known before. It
// stays here after it joined authors.json, so it is not recorded again.
type SearchFound struct {
	Name    string `json:"name,omitempty"`
	Artwork string `json:"artwork"` // the artwork it was found with
	FoundAt string `json:"found_at"`
}

// SearchWindow is the date window being read: artworks created from From to To (both
// included, YYYY-MM-DD). To is empty for the open window, which reaches up to now.
type SearchWindow struct {
	From string `json:"from"`
	To   string `json:"to,omitempty"`
	Page int    `json:"page"` // the last page of the window that held 60 artworks (0 = none yet)
}

// SearchCanary is a closed window that is known to have artworks, and how many pixiv
// announced for it.
type SearchCanary struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Total int    `json:"total"`
}

// SearchSkip is a range of days (both included) that was read already.
type SearchSkip struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// SearchCache is cache/pixiv/search.json.
type SearchCache struct {
	Window *SearchWindow `json:"window,omitempty"` // nil before the first run
	// Skip is written by hand: a window that would start inside this range starts the day
	// after it instead, and Skip is cleared once the search has got past it. It only moves the
	// start of a window; a window that starts before the range is read through it.
	Skip   *SearchSkip            `json:"skip,omitempty"`
	Canary *SearchCanary          `json:"canary,omitempty"`
	Users  map[string]SearchFound `json:"users"`
}

func (c *SearchCache) init() {
	if c.Users == nil {
		c.Users = map[string]SearchFound{}
	}
}

// searchWork is one artwork of a result page.
type searchWork struct {
	ID       string
	UserID   string
	UserName string
	Date     string // day it was created, YYYY-MM-DD as pixiv writes it ("" when unknown)
}

// searchPage is one parsed result page.
type searchPage struct {
	Works []searchWork // only artworks with a numeric id and author
	Last  int          // body.illustManga.lastPage: the last page pixiv lets one read (0 = unknown)
	Total int          // body.illustManga.total: the artworks of the whole search (0 = unknown)
}

// parseSearchPage reads the body of /ajax/search/artworks/<tag>: body.illustManga.data lists
// the artworks. Entries without an id or an author (advertisements) are skipped.
func parseSearchPage(body []byte) (searchPage, error) {
	var r struct {
		Error   bool            `json:"error"`
		Message string          `json:"message"`
		Body    json.RawMessage `json:"body"` // [] when pixiv reports an error
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return searchPage{}, err
	}
	if r.Error {
		msg := r.Message
		if msg == "" {
			msg = "pixiv API returned an error"
		}
		return searchPage{}, fmt.Errorf("%s", msg)
	}
	var b struct {
		IllustManga struct {
			Data []struct {
				ID         flexString `json:"id"`
				UserID     flexString `json:"userId"`
				UserName   flexString `json:"userName"`
				CreateDate flexString `json:"createDate"`
			} `json:"data"`
			LastPage flexString `json:"lastPage"`
			Total    flexString `json:"total"`
		} `json:"illustManga"`
	}
	if err := json.Unmarshal(r.Body, &b); err != nil {
		return searchPage{}, err
	}
	var p searchPage
	p.Last, _ = strconv.Atoi(strings.TrimSpace(string(b.IllustManga.LastPage)))
	p.Total, _ = strconv.Atoi(strings.TrimSpace(string(b.IllustManga.Total)))
	for _, d := range b.IllustManga.Data {
		if !isDigits(string(d.ID)) || !isDigits(string(d.UserID)) {
			continue
		}
		w := searchWork{ID: string(d.ID), UserID: string(d.UserID), UserName: strings.TrimSpace(string(d.UserName))}
		if c := string(d.CreateDate); len(c) >= 10 {
			if _, err := time.Parse(searchDateLayout, c[:10]); err == nil {
				w.Date = c[:10]
			}
		}
		p.Works = append(p.Works, w)
	}
	return p, nil
}

// searchPageURL is the search URL with p, scd and ecd set for the window (no ecd for the
// open window).
func searchPageURL(base string, w *SearchWindow, page int) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("p", strconv.Itoa(page))
	q.Set("scd", w.From)
	if w.To != "" {
		q.Set("ecd", w.To)
	} else {
		q.Del("ecd")
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// windowEnd is the last day of a window of the given length that starts at from.
func windowEnd(from time.Time, months int) time.Time {
	return from.AddDate(0, max(1, months), -1)
}

// settleWindow closes the open window once a whole window length has passed since its start,
// so that the search moves on to the next window instead of growing forever.
func settleWindow(w *SearchWindow, today time.Time, months int) {
	if w.To != "" {
		return
	}
	from, err := time.Parse(searchDateLayout, w.From)
	if err != nil {
		return
	}
	if end := windowEnd(from, months); end.Before(today) {
		w.To = end.Format(searchDateLayout)
	}
}

// searchPageIsLast reports whether page is the end of its window: an empty page, or the last
// page that the total of the response announces. Without a total, a short page is the end.
func searchPageIsLast(pg searchPage, page int) bool {
	switch {
	case len(pg.Works) == 0:
		return true
	case pg.Total > 0:
		return page >= (pg.Total+pixivSearchPageSize-1)/pixivSearchPageSize
	default:
		return len(pg.Works) < pixivSearchPageSize
	}
}

// slideFrom is where a window that hit the page limit starts again: the date of the last
// artwork of its last page, or the next day when that does not move the start forward.
func slideFrom(from string, works []searchWork) string {
	last := ""
	for _, w := range works {
		if w.Date > last {
			last = w.Date
		}
	}
	if last > from {
		return last
	}
	t, err := time.Parse(searchDateLayout, from)
	if err != nil {
		return from
	}
	return t.AddDate(0, 0, 1).Format(searchDateLayout)
}

// fetchSearchPage reads one result page of a window.
func (a *App) fetchSearchPage(ctx context.Context, base string, w *SearchWindow, page int) (searchPage, error) {
	u, err := searchPageURL(base, w, page)
	if err != nil {
		return searchPage{}, err
	}
	if err := a.pThrottle.wait(ctx); err != nil {
		return searchPage{}, err
	}
	headers := map[string]string{"Referer": pixivBase + "/", "Accept": "application/json"}
	if a.session != "" {
		headers["Cookie"] = "PHPSESSID=" + a.session
	}
	hitsBefore := a.rateLimitHits
	status, body, err := a.get(ctx, u, headers)
	if a.rateLimitHits > hitsBefore {
		a.pThrottle.d = min(a.pThrottle.d*2, 10*time.Second)
		log.Printf("pixiv delay increased to %s", a.pThrottle.d)
	}
	if err != nil {
		return searchPage{}, err
	}
	if status != http.StatusOK {
		return searchPage{}, fmt.Errorf("pixiv search %s..%s page %d: HTTP %d (check PIXIV_PHPSESSID)", w.From, w.To, page, status)
	}
	p, err := parseSearchPage(body)
	if err != nil {
		return searchPage{}, fmt.Errorf("pixiv search %s..%s page %d: %w", w.From, w.To, page, err)
	}
	return p, nil
}

// searchAccounts lists the accounts found through the search.
func (a *App) searchAccounts() []string {
	if a.search == nil {
		return nil
	}
	ids := make([]string, 0, len(a.search.Users))
	for id := range a.search.Users {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// searchOptions are the settings of runSearch.
type searchOptions struct {
	BaseURL  string
	From     time.Time // first day to read while the search has no state yet
	Months   int       // length of a window in months
	MaxPages int       // most pages to read this run (0 = no limit)
	Today    time.Time // zero = today (UTC); for tests
}

// searchRetryWaits are the pauses before a page that pixiv answered suspiciously is asked
// for again (a variable for the tests).
var searchRetryWaits = []time.Duration{10 * time.Second, 30 * time.Second}

// searchSuspicious reports whether the answer for a page of a closed window may be pixiv
// throttling instead of the truth: nothing or little on the first page, or an empty page that
// the announced total does not explain. (The open window is never suspicious: ending early
// there costs nothing, it is read again next run.)
func searchSuspicious(pg searchPage, page int, closed bool) bool {
	switch {
	case !closed:
		return false
	case page == 1:
		return len(pg.Works) < pixivSearchPageSize
	case len(pg.Works) == 0:
		return !(pg.Total > 0 && page >= (pg.Total+pixivSearchPageSize-1)/pixivSearchPageSize)
	}
	return false
}

// searchCanaryHealthy asks for the first page of the canary window and reports whether pixiv
// answers as it did when the canary was set. Without a canary there is nothing to compare
// with, and the answer is believed.
func (a *App) searchCanaryHealthy(ctx context.Context, base string) (healthy bool, err error) {
	c := a.search.Canary
	if c == nil {
		return true, nil
	}
	pg, err := a.fetchSearchPage(ctx, base, &SearchWindow{From: c.From, To: c.To}, 1)
	if err != nil {
		return false, err
	}
	return len(pg.Works) > 0 && (c.Total == 0 || pg.Total*10 >= c.Total*9), nil
}

// fetchSearchChecked reads a page and checks a suspicious answer against the canary, waiting
// and asking again while pixiv looks throttled. ok is false when the answer could not be
// believed; requests counts the requests made.
func (a *App) fetchSearchChecked(ctx context.Context, base string, w *SearchWindow, page int) (pg searchPage, requests int, ok bool, err error) {
	for attempt := 0; ; attempt++ {
		pg, err = a.fetchSearchPage(ctx, base, w, page)
		requests++
		if err != nil {
			return pg, requests, false, err
		}
		if !searchSuspicious(pg, page, w.To != "") {
			return pg, requests, true, nil
		}
		healthy, err := a.searchCanaryHealthy(ctx, base)
		if a.search.Canary != nil {
			requests++
		}
		if err != nil {
			return pg, requests, false, err
		}
		if healthy {
			return pg, requests, true, nil
		}
		if attempt >= len(searchRetryWaits) {
			return pg, requests, false, nil
		}
		wait := searchRetryWaits[attempt]
		log.Printf("pixiv search: window %s..%s page %d has %d artworks, but the canary window answers differently: pixiv looks throttled, waiting %s", w.From, w.To, page, len(pg.Works), wait)
		select {
		case <-ctx.Done():
			return pg, requests, false, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// runSearch reads the windows from the saved one on and remembers the authors that are not
// known yet. Returns how many new accounts were found. A failure only warns: what was found
// so far is kept, and the saved window and page stay where the last page that went on was.
func (a *App) runSearch(ctx context.Context, o searchOptions) int {
	if a.search == nil {
		a.search = &SearchCache{}
	}
	a.search.init()
	today := o.Today
	if today.IsZero() {
		today = time.Now().UTC()
	}
	today = time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
	known := a.corePixivAccounts()
	for _, id := range a.extraAccounts() { // kknow.cc / Telegram accounts and those found before
		known[id] = true
	}
	if a.search.Window == nil {
		a.search.Window = &SearchWindow{From: o.From.Format(searchDateLayout)}
	}
	fetched, found, windows := 0, 0, 0

outer:
	for ctx.Err() == nil {
		w := a.search.Window
		if _, err := time.Parse(searchDateLayout, w.From); err != nil {
			log.Printf("warning: pixiv search: bad window start %q in the cache", w.From)
			break
		}
		settleWindow(w, today, o.Months)
		log.Printf("pixiv search: reading window %s..%s from page %d", w.From, w.To, max(1, w.Page))
		winPages, winTotal := 0, 0
		done := false // the window is read to its end
		for page := max(1, w.Page); ctx.Err() == nil; page++ {
			if o.MaxPages > 0 && fetched >= o.MaxPages {
				break outer
			}
			pg, n, ok, err := a.fetchSearchChecked(ctx, o.BaseURL, w, page)
			fetched += n
			if err != nil {
				log.Printf("warning: pixiv search stopped in window %s..%s: %v", w.From, w.To, err)
				break outer
			}
			if !ok {
				log.Printf("warning: pixiv search stopped: window %s..%s page %d came back with %d artworks (announced total %d) while the canary window answered differently; the window stays where it is and is tried again next run",
					w.From, w.To, page, len(pg.Works), pg.Total)
				break outer
			}
			winPages++
			winTotal = max(winTotal, pg.Total)
			if page == 1 && w.To != "" && len(pg.Works) > 0 && (a.search.Canary == nil || pg.Total > a.search.Canary.Total) {
				a.search.Canary = &SearchCanary{From: w.From, To: w.To, Total: pg.Total}
			}
			for _, wk := range pg.Works {
				if known[wk.UserID] {
					continue
				}
				known[wk.UserID] = true
				a.search.Users[wk.UserID] = SearchFound{Name: wk.UserName, Artwork: wk.ID, FoundAt: time.Now().UTC().Format(time.RFC3339)}
				found++
			}
			if searchPageIsLast(pg, page) {
				done = true // the end of the window
				break
			}
			w.Page = page
			if fetched%25 == 0 {
				if err := a.saveAll(); err != nil {
					log.Printf("warning: saving progress: %v", err)
				}
				log.Printf("pixiv search: window %s..%s page %d of %d, %d new accounts so far", w.From, w.To, page, (winTotal+pixivSearchPageSize-1)/pixivSearchPageSize, found)
			}
			if pg.Last > 0 && page >= pg.Last {
				// more artworks than pixiv serves: go on from the last date read
				w.From, w.Page = slideFrom(w.From, pg.Works), 0
				log.Printf("pixiv search: page limit reached, the window goes on from %s", w.From)
				done = w.To != "" && w.From > w.To
				break
			}
		}
		if ctx.Err() != nil {
			break
		}
		if !done {
			continue // the window moved: read it again from its new start
		}
		log.Printf("pixiv search: window %s..%s read to its end: %d pages this time, pixiv announced %d artworks", w.From, w.To, winPages, winTotal)
		if w.To == "" {
			break // the open window is up to date; it is read again from its saved page next run
		}
		to, err := time.Parse(searchDateLayout, w.To)
		if err != nil {
			log.Printf("warning: pixiv search: bad window end %q in the cache", w.To)
			break
		}
		windows++
		next := &SearchWindow{From: to.AddDate(0, 0, 1).Format(searchDateLayout)}
		if k := a.search.Skip; k != nil {
			_, errFrom := time.Parse(searchDateLayout, k.From)
			skipTo, errTo := time.Parse(searchDateLayout, k.To)
			switch {
			case errFrom != nil || errTo != nil:
				log.Printf("warning: pixiv search: bad \"skip\" range %s..%s in the cache, ignored", k.From, k.To)
				a.search.Skip = nil
			case next.From >= k.From && next.From <= k.To:
				next.From = skipTo.AddDate(0, 0, 1).Format(searchDateLayout)
				log.Printf("pixiv search: skipping %s..%s as the cache says, the next window starts at %s", k.From, k.To, next.From)
				a.search.Skip = nil
			case next.From > k.To:
				a.search.Skip = nil // already past it
			}
		}
		a.search.Window = next
	}
	w := a.search.Window
	log.Printf("pixiv search: %d requests this run, %d windows finished, %d new accounts (%d found in total); now at %s..%s page %d",
		fetched, windows, found, len(a.search.Users), w.From, w.To, w.Page)
	return found
}

// saveSearch writes cache/pixiv/search.json (nothing when the step never ran).
func (a *App) saveSearch() error {
	if a.search == nil || a.searchPath == "" {
		return nil
	}
	a.search.init()
	return saveJSON(a.searchPath, a.search)
}
