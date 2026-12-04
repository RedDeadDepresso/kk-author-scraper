package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

type tw struct{ id, user, name, date string } // a test artwork

// searchBody builds a result page without a total: an advertisement entry plus the artworks.
func searchBody(works []tw, last int) string { return searchBodyTotal(works, last, 0) }

// searchBodyTotal is searchBody with the total of the search (0 = pixiv sends none).
func searchBodyTotal(works []tw, last, total int) string {
	items := []string{`{"isAdContainer":true}`}
	for _, w := range works {
		items = append(items, fmt.Sprintf(`{"id":%q,"userId":%q,"userName":%q,"createDate":"%sT12:00:00+09:00","tags":["x"]}`, w.id, w.user, w.name, w.date))
	}
	totalField := ""
	if total > 0 {
		totalField = fmt.Sprintf(`"total":%d,`, total)
	}
	return fmt.Sprintf(`{"error":false,"message":"","body":{"illustManga":{"data":[%s],%s"lastPage":%d},"popular":{"recent":[],"permanent":[]}}}`, strings.Join(items, ","), totalField, last)
}

// pageWorks makes count artworks of accounts first..first+count-1, all created on date.
func pageWorks(first, count int, date string) []tw {
	var w []tw
	for i := 0; i < count; i++ {
		w = append(w, tw{strconv.Itoa(9000000 + first + i), strconv.Itoa(first + i), "user" + strconv.Itoa(first+i), date})
	}
	return w
}

// req is what a request asked for.
type req struct {
	scd, ecd string
	p        int
}

func searchTestApp(t *testing.T, requests *[]req, answer func(r req) (int, string)) *App {
	t.Helper()
	a := &App{
		mapping:    &Mapping{},
		session:    "sess",
		search:     &SearchCache{Users: map[string]SearchFound{}},
		searchPath: filepath.Join(t.TempDir(), "pixiv", "search.json"),
		http: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			q := r.URL.Query()
			if q.Get("order") != "date" || q.Get("s_mode") != "s_tag" || q.Get("mode") != "all" ||
				!strings.Contains(r.URL.EscapedPath(), "%E3%82%B3%E3%82%A4%E3%82%AB%E3%83%84") {
				t.Errorf("search changed: %s", r.URL)
			}
			if r.Header.Get("Cookie") != "PHPSESSID=sess" {
				t.Errorf("cookie = %q", r.Header.Get("Cookie"))
			}
			p, _ := strconv.Atoi(q.Get("p"))
			rq := req{scd: q.Get("scd"), ecd: q.Get("ecd"), p: p}
			*requests = append(*requests, rq)
			status, body := answer(rq)
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
		})},
	}
	a.mapping.init()
	return a
}

func day(s string) time.Time {
	d, err := time.Parse(searchDateLayout, s)
	if err != nil {
		panic(err)
	}
	return d
}

func opts(from, today string, months, maxPages int) searchOptions {
	return searchOptions{BaseURL: pixivSearchDefaultURL, From: day(from), Months: months, MaxPages: maxPages, Today: day(today)}
}

func TestParseSearchPage(t *testing.T) {
	p, err := parseSearchPage([]byte(searchBody([]tw{{"1", "10", " Anna ", "2014-07-12"}, {"2", "x", "bad user id", "2014-07-13"}, {"3", "11", "", ""}}, 1000)))
	if err != nil {
		t.Fatal(err)
	}
	want := []searchWork{{ID: "1", UserID: "10", UserName: "Anna", Date: "2014-07-12"}, {ID: "3", UserID: "11"}}
	// the third artwork has no day in its createDate, so it has no date
	if !reflect.DeepEqual(p.Works, want) || p.Last != 1000 {
		t.Errorf("got %+v", p)
	}
	// numeric ids are accepted too
	p, err = parseSearchPage([]byte(`{"error":false,"body":{"illustManga":{"data":[{"id":5,"userId":6,"userName":"n"}],"total":540730,"lastPage":"7"}}}`))
	if err != nil || len(p.Works) != 1 || p.Works[0].UserID != "6" || p.Works[0].Date != "" || p.Last != 7 || p.Total != 540730 {
		t.Errorf("numeric ids: %+v %v", p, err)
	}
	// pixiv's own error comes with "body": []
	if _, err := parseSearchPage([]byte(`{"error":true,"message":"nope","body":[]}`)); err == nil || err.Error() != "nope" {
		t.Errorf("error = %v", err)
	}
	if _, err := parseSearchPage([]byte(`<html>`)); err == nil {
		t.Error("broken JSON must fail")
	}
}

func TestSearchPageURL(t *testing.T) {
	u, err := searchPageURL(pixivSearchDefaultURL, &SearchWindow{From: "2018-01-01", To: "2018-12-31"}, 17)
	if err != nil {
		t.Fatal(err)
	}
	pu, _ := url.Parse(u)
	q := pu.Query()
	if q.Get("p") != "17" || q.Get("scd") != "2018-01-01" || q.Get("ecd") != "2018-12-31" || q.Get("mode") != "all" ||
		q.Get("ai_type") != "0" || q.Get("lang") != "en" || pu.EscapedPath() != "/ajax/search/artworks/%E3%82%B3%E3%82%A4%E3%82%AB%E3%83%84" {
		t.Errorf("url = %s", u)
	}
	// the open window has no end date, even when the base URL has one
	u, _ = searchPageURL(pixivSearchDefaultURL+"&ecd=2000-01-01", &SearchWindow{From: "2026-01-01"}, 1)
	if strings.Contains(u, "ecd") || !strings.Contains(u, "scd=2026-01-01") {
		t.Errorf("open window url = %s", u)
	}
}

func TestSettleAndSlide(t *testing.T) {
	w := &SearchWindow{From: "2019-01-01"}
	settleWindow(w, day("2019-12-31"), 12)
	if w.To != "" {
		t.Errorf("a window that reaches today stays open, got to=%q", w.To)
	}
	settleWindow(w, day("2020-01-01"), 12)
	if w.To != "2019-12-31" {
		t.Errorf("to = %q", w.To)
	}
	settleWindow(w, day("2030-01-01"), 1) // closed windows keep their end
	if w.To != "2019-12-31" {
		t.Errorf("to = %q", w.To)
	}
	works := []searchWork{{Date: "2018-02-01"}, {Date: "2018-03-10"}, {Date: ""}}
	if got := slideFrom("2018-01-01", works); got != "2018-03-10" {
		t.Errorf("slide = %s", got)
	}
	// no progress possible from the dates: the next day
	if got := slideFrom("2018-03-10", works); got != "2018-03-11" {
		t.Errorf("slide = %s", got)
	}
	if got := slideFrom("2018-03-10", nil); got != "2018-03-11" {
		t.Errorf("slide = %s", got)
	}
}

func TestRunSearchWindows(t *testing.T) {
	var reqs []req
	a := searchTestApp(t, &reqs, func(r req) (int, string) {
		switch r.scd {
		case "2018-01-01":
			return 200, searchBody(pageWorks(1, 30, "2018-05-05"), 1000)
		case "2019-01-01":
			return 200, searchBody(nil, 1000) // nothing in this window
		case "2020-01-01":
			return 200, searchBody(pageWorks(500, 5, "2020-03-03"), 1000)
		}
		t.Errorf("unexpected window %+v", r)
		return 404, ""
	})
	a.mapping.PixivUsers["1"] = &PixivUser{ID: "1"}   // known through the mapping
	a.search.Users["2"] = SearchFound{Artwork: "old"} // found by an earlier run
	found := a.runSearch(context.Background(), opts("2018-01-01", "2020-06-15", 12, 0))

	want := []req{{"2018-01-01", "2018-12-31", 1}, {"2019-01-01", "2019-12-31", 1}, {"2018-01-01", "2018-12-31", 1} /* canary */, {"2020-01-01", "", 1}}
	if !reflect.DeepEqual(reqs, want) {
		t.Fatalf("requests = %+v", reqs)
	}
	if found != 28+5 {
		t.Errorf("found = %d, want 33", found)
	}
	if _, ok := a.search.Users["1"]; ok {
		t.Error("an account of the mapping must be skipped")
	}
	if a.search.Users["2"].Artwork != "old" {
		t.Errorf("an account found before must not be recorded again: %+v", a.search.Users["2"])
	}
	if f := a.search.Users["3"]; f.Name != "user3" || f.Artwork != "9000003" || f.FoundAt == "" {
		t.Errorf("found 3 = %+v", f)
	}
	// the closed windows are done; the open one is where the next run goes on
	if w := a.search.Window; w.From != "2020-01-01" || w.To != "" || w.Page != 0 {
		t.Errorf("window = %+v", w)
	}
	// the new accounts are handed on like the kknow.cc / Telegram ones
	if ids := a.extraAccounts(); len(ids) != 2+28+5-1 { // "2" is in both counts
		t.Errorf("extra accounts: %d", len(ids))
	}

	// a later run reads the open window again (new artworks may have come)
	reqs = nil
	a.runSearch(context.Background(), opts("2018-01-01", "2020-06-16", 12, 0))
	if !reflect.DeepEqual(reqs, []req{{"2020-01-01", "", 1}}) {
		t.Errorf("second run requests = %+v", reqs)
	}

	// the cache survives a save and a load
	if err := a.saveSearch(); err != nil {
		t.Fatal(err)
	}
	var back SearchCache
	if err := loadJSON(a.searchPath, &back); err != nil || !reflect.DeepEqual(back.Window, a.search.Window) || len(back.Users) != len(a.search.Users) {
		t.Errorf("reload: %v %+v users %d", err, back.Window, len(back.Users))
	}
}

func TestRunSearchResumesInsideAWindow(t *testing.T) {
	var reqs []req
	full := map[int]bool{1: true, 2: true, 3: false}
	a := searchTestApp(t, &reqs, func(r req) (int, string) {
		if r.scd != "2018-01-01" {
			return 200, searchBody(nil, 1000)
		}
		n := 4
		if full[r.p] {
			n = 60
		}
		return 200, searchBody(pageWorks(r.p*100, n, "2018-06-01"), 1000)
	})
	// a cap of pages per run stops in the middle of the window
	a.runSearch(context.Background(), opts("2018-01-01", "2020-06-15", 12, 2))
	if want := []req{{"2018-01-01", "2018-12-31", 1}, {"2018-01-01", "2018-12-31", 2}}; !reflect.DeepEqual(reqs, want) {
		t.Fatalf("requests = %+v", reqs)
	}
	if w := a.search.Window; w.From != "2018-01-01" || w.To != "2018-12-31" || w.Page != 2 {
		t.Fatalf("window = %+v", w)
	}
	// the next run starts at the saved page, finishes the window and goes on to the next ones
	reqs = nil
	a.runSearch(context.Background(), opts("2018-01-01", "2020-06-15", 12, 0))
	want := []req{{"2018-01-01", "2018-12-31", 2}, {"2018-01-01", "2018-12-31", 3}, {"2019-01-01", "2019-12-31", 1}, {"2018-01-01", "2018-12-31", 1} /* canary */, {"2020-01-01", "", 1}}
	if !reflect.DeepEqual(reqs, want) {
		t.Fatalf("second run requests = %+v", reqs)
	}
	// a stale open window is closed and the search moves on
	reqs = nil
	a.search.Window = &SearchWindow{From: "2019-01-01"}
	a.runSearch(context.Background(), opts("2018-01-01", "2020-06-15", 12, 0))
	if want := []req{{"2019-01-01", "2019-12-31", 1}, {"2018-01-01", "2018-12-31", 1} /* canary */, {"2020-01-01", "", 1}}; !reflect.DeepEqual(reqs, want) {
		t.Errorf("stale window requests = %+v", reqs)
	}
}

func TestRunSearchPageLimitSlidesTheWindow(t *testing.T) {
	var reqs []req
	a := searchTestApp(t, &reqs, func(r req) (int, string) {
		switch {
		case r.scd == "2018-01-01" && r.p == 1:
			return 200, searchBody(pageWorks(100, 60, "2018-02-01"), 2) // lastPage = 2
		case r.scd == "2018-01-01" && r.p == 2:
			w := pageWorks(200, 60, "2018-03-10") // the last page ends on March 10th
			return 200, searchBody(w, 2)
		case r.scd == "2018-03-10":
			return 200, searchBody(pageWorks(300, 7, "2018-03-11"), 2) // short: the window is done
		}
		return 200, searchBody(nil, 2)
	})
	a.runSearch(context.Background(), opts("2018-01-01", "2019-06-01", 12, 0))
	want := []req{
		{"2018-01-01", "2018-12-31", 1}, {"2018-01-01", "2018-12-31", 2}, // page limit
		{"2018-03-10", "2018-12-31", 1}, // same window, from the last date read
		{"2018-01-01", "2018-12-31", 1}, // canary: this window has only 7 artworks
		{"2019-01-01", "", 1},           // next window (the open one: it reaches past today)
	}
	if !reflect.DeepEqual(reqs, want) {
		t.Fatalf("requests = %+v", reqs)
	}
	if got := len(a.search.Users); got != 60+60+7 {
		t.Errorf("users = %d", got)
	}
}

func TestRunSearchPageLimitWithoutProgressMovesOneDay(t *testing.T) {
	var reqs []req
	a := searchTestApp(t, &reqs, func(r req) (int, string) {
		if r.scd == "2018-01-01" {
			return 200, searchBody(pageWorks(100, 60, "2018-01-01"), 1) // all on the first day
		}
		return 200, searchBody(nil, 1)
	})
	a.runSearch(context.Background(), opts("2018-01-01", "2018-01-02", 12, 5))
	if len(reqs) < 2 || reqs[1].scd != "2018-01-02" || reqs[1].p != 1 {
		t.Errorf("requests = %+v", reqs)
	}
}

func TestRunSearchErrorKeepsState(t *testing.T) {
	var reqs []req
	a := searchTestApp(t, &reqs, func(r req) (int, string) {
		if r.p == 3 {
			return 403, "{}"
		}
		return 200, searchBody(pageWorks(r.p*100, 60, "2018-06-01"), 1000)
	})
	a.runSearch(context.Background(), opts("2018-01-01", "2020-06-15", 12, 0))
	if len(reqs) != 3 {
		t.Fatalf("requests = %+v", reqs)
	}
	if w := a.search.Window; w.From != "2018-01-01" || w.To != "2018-12-31" || w.Page != 2 {
		t.Errorf("window = %+v (want the last full page, 2)", w)
	}
	if len(a.search.Users) != 120 {
		t.Errorf("users = %d", len(a.search.Users))
	}
}

func TestSearchAccountsNilSafe(t *testing.T) {
	a := &App{}
	if got := a.searchAccounts(); got != nil {
		t.Errorf("got %v", got)
	}
	if err := a.saveSearch(); err != nil {
		t.Error(err)
	}
}

func TestSearchPageIsLast(t *testing.T) {
	full := searchPage{Works: make([]searchWork, 60)}
	short := searchPage{Works: make([]searchWork, 58)}
	cases := []struct {
		name string
		pg   searchPage
		page int
		want bool
	}{
		{"empty page", searchPage{Total: 9999}, 3, true},
		{"empty page without total", searchPage{}, 1, true},
		{"short page in the middle", searchPage{Works: short.Works, Total: 300}, 2, false},
		{"last page by total", searchPage{Works: short.Works, Total: 118}, 2, true},
		{"full last page by total", searchPage{Works: full.Works, Total: 120}, 2, true},
		{"full page before the last", searchPage{Works: full.Works, Total: 121}, 2, false},
		{"total below the page", searchPage{Works: full.Works, Total: 60}, 2, true},
		{"no total: short page ends", short, 1, true},
		{"no total: full page goes on", full, 1, false},
	}
	for _, c := range cases {
		if got := searchPageIsLast(c.pg, c.page); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestRunSearchShortPageInTheMiddleDoesNotEndTheWindow(t *testing.T) {
	var reqs []req
	a := searchTestApp(t, &reqs, func(r req) (int, string) {
		if r.scd != "2018-01-01" {
			return 200, searchBody(nil, 1000)
		}
		n := map[int]int{1: 58, 2: 59, 3: 12}[r.p] // 129 artworks announced: 3 pages
		return 200, searchBodyTotal(pageWorks(r.p*100, n, "2018-06-01"), 1000, 129)
	})
	// stopped after two pages: both are saved although neither holds 60 artworks
	a.runSearch(context.Background(), opts("2018-01-01", "2020-06-15", 12, 2))
	if w := a.search.Window; w.From != "2018-01-01" || w.To != "2018-12-31" || w.Page != 2 {
		t.Fatalf("window = %+v", w)
	}
	reqs = nil
	a.runSearch(context.Background(), opts("2018-01-01", "2020-06-15", 12, 0))
	want := []req{{"2018-01-01", "2018-12-31", 2}, {"2018-01-01", "2018-12-31", 3}, {"2019-01-01", "2019-12-31", 1}, {"2018-01-01", "2018-12-31", 1} /* canary */, {"2020-01-01", "", 1}}
	if !reflect.DeepEqual(reqs, want) {
		t.Errorf("requests = %+v", reqs)
	}
}

func TestRunSearchEmptyPageEndsTheWindow(t *testing.T) {
	var reqs []req
	a := searchTestApp(t, &reqs, func(r req) (int, string) {
		if r.scd == "2018-01-01" && r.p == 1 {
			return 200, searchBodyTotal(pageWorks(100, 60, "2018-06-01"), 1000, 500) // announces 9 pages
		}
		return 200, searchBodyTotal(nil, 1000, 500) // but there is nothing more
	})
	a.runSearch(context.Background(), opts("2018-01-01", "2019-06-01", 12, 0))
	want := []req{{"2018-01-01", "2018-12-31", 1}, {"2018-01-01", "2018-12-31", 2}, {"2018-01-01", "2018-12-31", 1} /* canary */, {"2019-01-01", "", 1}}
	if !reflect.DeepEqual(reqs, want) {
		t.Errorf("requests = %+v", reqs)
	}
}

func TestRunSearchStopsAtTheAnnouncedLastPage(t *testing.T) {
	var reqs []req
	a := searchTestApp(t, &reqs, func(r req) (int, string) {
		if r.scd == "2018-01-01" {
			return 200, searchBodyTotal(pageWorks(r.p*100, 60, "2018-06-01"), 2, 120) // exactly 2 full pages, page limit 2
		}
		return 200, searchBodyTotal(nil, 1000, 0)
	})
	a.runSearch(context.Background(), opts("2018-01-01", "2019-06-01", 12, 0))
	// no page 3 and no slide although page 2 is the page limit: the window holds exactly 120 artworks
	want := []req{{"2018-01-01", "2018-12-31", 1}, {"2018-01-01", "2018-12-31", 2}, {"2019-01-01", "", 1}}
	if !reflect.DeepEqual(reqs, want) {
		t.Errorf("requests = %+v", reqs)
	}
}

// noRetryWait makes the pauses of a throttled pixiv instant for the test.
func noRetryWait(t *testing.T) {
	t.Helper()
	old := searchRetryWaits
	searchRetryWaits = []time.Duration{0, 0}
	t.Cleanup(func() { searchRetryWaits = old })
}

// A throttled pixiv answers every page with nothing. The windows it empties must not count
// as read: this is what skipped 2021-2025 in the first CI run.
func TestRunSearchThrottledPixivDoesNotSkipWindows(t *testing.T) {
	noRetryWait(t)
	var reqs []req
	throttled := false
	a := searchTestApp(t, &reqs, func(r req) (int, string) {
		if throttled {
			return 200, searchBody(nil, 1000)
		}
		return 200, searchBodyTotal(pageWorks(r.p*100, 60, "2018-06-01"), 1000, 120)
	})
	// 2018 is read normally (two pages of 60)
	a.runSearch(context.Background(), opts("2018-01-01", "2019-06-01", 12, 0))
	// ... then pixiv starts to throttle
	a.search.Window = &SearchWindow{From: "2019-01-01"}
	a.search.Canary = &SearchCanary{From: "2018-01-01", To: "2018-12-31", Total: 120}
	throttled = true
	reqs = nil
	a.runSearch(context.Background(), opts("2018-01-01", "2021-06-15", 12, 0))
	// the page was asked for, the canary was empty too, and the same again after each wait
	want := []req{
		{"2019-01-01", "2019-12-31", 1}, {"2018-01-01", "2018-12-31", 1},
		{"2019-01-01", "2019-12-31", 1}, {"2018-01-01", "2018-12-31", 1},
		{"2019-01-01", "2019-12-31", 1}, {"2018-01-01", "2018-12-31", 1},
	}
	if !reflect.DeepEqual(reqs, want) {
		t.Fatalf("requests = %+v", reqs)
	}
	if w := a.search.Window; w.From != "2019-01-01" || w.To != "2019-12-31" || w.Page != 0 {
		t.Errorf("the window must stay where it was, got %+v", w)
	}
	// the next run, with pixiv back to normal, reads the window
	throttled = false
	reqs = nil
	a.runSearch(context.Background(), opts("2018-01-01", "2021-06-15", 12, 0))
	if len(reqs) == 0 || reqs[0].scd != "2019-01-01" || a.search.Window.From == "2019-01-01" {
		t.Errorf("requests = %+v, window = %+v", reqs, a.search.Window)
	}
}

func TestRunSearchThrottledInTheMiddleOfAWindow(t *testing.T) {
	noRetryWait(t)
	var reqs []req
	throttled := false
	a := searchTestApp(t, &reqs, func(r req) (int, string) {
		switch {
		case r.scd == "2017-01-01" && throttled: // the canary stops answering
			return 200, searchBody(nil, 1000)
		case r.scd == "2017-01-01": // the canary
			return 200, searchBody(pageWorks(900, 60, "2017-06-01"), 1000)
		case r.scd == "2018-01-01" && r.p < 3:
			return 200, searchBody(pageWorks(r.p*100, 60, "2018-06-01"), 1000)
		}
		return 200, searchBody(nil, 1000) // page 3 of 2018 and everything later: nothing, no total
	})
	a.search.Canary = &SearchCanary{From: "2017-01-01", To: "2017-12-31", Total: 0}
	// pixiv is fine: an empty page 3 is the end of the window
	a.runSearch(context.Background(), opts("2018-01-01", "2019-06-01", 12, 0))
	if a.search.Window.From != "2019-01-01" {
		t.Errorf("window = %+v", a.search.Window)
	}
	// pixiv is throttled: the same page is not the end
	a.search = &SearchCache{Users: map[string]SearchFound{}, Canary: a.search.Canary}
	throttled = true
	a.runSearch(context.Background(), opts("2018-01-01", "2019-06-01", 12, 0))
	if w := a.search.Window; w.From != "2018-01-01" || w.To != "2018-12-31" || w.Page != 2 {
		t.Errorf("window = %+v (want it to stay at the last page that went on, 2)", w)
	}
}

func TestRunSearchEmptyWindowIsBelievedWhenTheCanaryAnswers(t *testing.T) {
	var reqs []req
	a := searchTestApp(t, &reqs, func(r req) (int, string) {
		if r.scd == "2018-01-01" {
			return 200, searchBodyTotal(pageWorks(100, 60, "2018-06-01"), 1000, 60)
		}
		return 200, searchBody(nil, 1000) // nothing in 2019, but pixiv is fine
	})
	a.runSearch(context.Background(), opts("2018-01-01", "2020-06-15", 12, 0))
	want := []req{{"2018-01-01", "2018-12-31", 1}, {"2019-01-01", "2019-12-31", 1}, {"2018-01-01", "2018-12-31", 1}, {"2020-01-01", "", 1}}
	if !reflect.DeepEqual(reqs, want) {
		t.Errorf("requests = %+v", reqs)
	}
	if a.search.Window.From != "2020-01-01" {
		t.Errorf("window = %+v", a.search.Window)
	}
}

func TestSearchCanaryIsTheBiggestClosedWindow(t *testing.T) {
	var reqs []req
	a := searchTestApp(t, &reqs, func(r req) (int, string) {
		total := map[string]int{"2018-01-01": 100, "2019-01-01": 5000, "2020-01-01": 300}[r.scd]
		return 200, searchBodyTotal(pageWorks(r.p*100, 60, "2018-06-01"), 1000, total)
	})
	a.runSearch(context.Background(), opts("2018-01-01", "2021-06-15", 12, 6))
	if c := a.search.Canary; c == nil || c.From != "2019-01-01" || c.To != "2019-12-31" || c.Total != 5000 {
		t.Errorf("canary = %+v", c)
	}
}

func TestRunSearchSkipsAReadRange(t *testing.T) {
	var reqs []req
	a := searchTestApp(t, &reqs, func(r req) (int, string) {
		return 200, searchBodyTotal(pageWorks(r.p*100, 60, "2018-06-01"), 1000, 60) // one full page per window
	})
	// 2021 .. 2025 are read in order; only the start of the window after 2025 moves
	a.search.Window = &SearchWindow{From: "2021-01-01"}
	a.search.Skip = &SearchSkip{From: "2026-01-01", To: "2026-09-07"}
	a.runSearch(context.Background(), opts("2018-01-01", "2026-12-04", 12, 0))
	want := []req{
		{"2021-01-01", "2021-12-31", 1}, {"2022-01-01", "2022-12-31", 1}, {"2023-01-01", "2023-12-31", 1},
		{"2024-01-01", "2024-12-31", 1}, {"2025-01-01", "2025-12-31", 1},
		{"2026-09-08", "", 1}, // 2026-01-01 lies in the skipped range
	}
	if !reflect.DeepEqual(reqs, want) {
		t.Fatalf("requests = %+v", reqs)
	}
	if a.search.Skip != nil {
		t.Errorf("skip must be cleared once it is used: %+v", a.search.Skip)
	}

	// a range the search is already past is dropped, and a bad one is ignored
	for _, k := range []*SearchSkip{{From: "2019-01-01", To: "2019-06-30"}, {From: "x", To: "y"}} {
		reqs = nil
		a.search.Window = &SearchWindow{From: "2021-01-01"}
		a.search.Skip = k
		a.runSearch(context.Background(), opts("2018-01-01", "2026-12-04", 12, 2))
		want = []req{{"2021-01-01", "2021-12-31", 1}, {"2022-01-01", "2022-12-31", 1}}
		if !reflect.DeepEqual(reqs, want) || a.search.Skip != nil {
			t.Errorf("skip %+v: requests = %+v, skip left = %+v", k, reqs, a.search.Skip)
		}
	}

	// a range that lies ahead of the next window does not move it yet
	reqs = nil
	a.search.Window = &SearchWindow{From: "2021-01-01"}
	a.search.Skip = &SearchSkip{From: "2026-01-01", To: "2026-09-07"}
	a.runSearch(context.Background(), opts("2018-01-01", "2026-12-04", 12, 1))
	if want = []req{{"2021-01-01", "2021-12-31", 1}}; !reflect.DeepEqual(reqs, want) || a.search.Skip == nil || a.search.Window.From != "2022-01-01" {
		t.Errorf("requests = %+v, skip = %+v, window = %+v", reqs, a.search.Skip, a.search.Window)
	}
}

func TestSearchSuspicious(t *testing.T) {
	full := make([]searchWork, 60)
	cases := []struct {
		name   string
		pg     searchPage
		page   int
		closed bool
		want   bool
	}{
		{"open window is never suspicious", searchPage{}, 1, false, false},
		{"empty first page", searchPage{}, 1, true, true},
		{"small first page", searchPage{Works: make([]searchWork, 7)}, 1, true, true},
		{"full first page", searchPage{Works: full}, 1, true, false},
		{"empty page the total does not explain", searchPage{Total: 900}, 4, true, true},
		{"empty page without total", searchPage{}, 4, true, true},
		{"empty page after the announced last one", searchPage{Total: 180}, 4, true, false},
		{"short page in the middle", searchPage{Works: make([]searchWork, 58), Total: 900}, 4, true, false},
	}
	for _, c := range cases {
		if got := searchSuspicious(c.pg, c.page, c.closed); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
