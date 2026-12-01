package main

import (
	"context"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

// trimmed from a real /ajax/user/<id>/recommends?userNum=20&workNum=3&isR18=true&lang=en answer
const recsBody = `{"error":false,"message":"","body":{
"recommendUsers":[{"userId":"16308106","illustIds":["1"],"novelIds":[]},{"userId":"971621","illustIds":["2"],"novelIds":[]},{"userId":"70382011","illustIds":[],"novelIds":[]},{"userId":"971621","illustIds":[],"novelIds":[]}],
"thumbnails":{"illust":[],"novel":[]},
"users":[{"userId":"16308106","name":"SBZ"},{"userId":"971621","name":"Numb"},{"userId":"70382011","name":"Frankme"}]}}`

type recsRoundTrip func(*http.Request) (*http.Response, error)

func (f recsRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func recsRespond(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func recsTestApp(t *testing.T, requests *[]string, answer func(id string) (int, string)) *App {
	t.Helper()
	a := &App{
		mapping:      &Mapping{},
		recs:         &RecommendCache{},
		profileCache: map[string]ProfileEntry{},
		http: &http.Client{Transport: recsRoundTrip(func(r *http.Request) (*http.Response, error) {
			*requests = append(*requests, r.URL.String())
			id := strings.Split(r.URL.Path, "/")[3]
			st, b := answer(id)
			return recsRespond(st, b), nil
		})},
	}
	a.mapping.init()
	a.recs.init()
	a.fileIdx = newAuthorIndex()
	return a
}

func TestParseRecommends(t *testing.T) {
	got, err := parseRecommends([]byte(recsBody))
	if err != nil {
		t.Fatal(err)
	}
	want := []recUser{{"16308106", "SBZ"}, {"971621", "Numb"}, {"70382011", "Frankme"}} // duplicate dropped, order kept
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if _, err := parseRecommends([]byte(`{"error":true,"message":"nope","body":[]}`)); err == nil {
		t.Error("an error answer must be an error")
	}
}

func TestRunRecommendsSkipsKnown(t *testing.T) {
	var reqs []string
	a := recsTestApp(t, &reqs, func(string) (int, string) { return 200, recsBody })
	// seed 1000 is in authors.json, 971621 is already an author, 70382011 came from kknow.cc
	a.fileIdx.add(&fileAuthor{Name: "Seed", Links: []string{pixivBase + "/users/1000"}})
	a.mapping.PixivUsers["971621"] = &PixivUser{ID: "971621"}
	a.kknow = &KknowCache{Users: map[string]kknowUser{"70382011": {}}}

	n := a.runRecommends(context.Background(), time.Hour, 0, false)
	if n != 1 || len(a.recs.Found) != 1 {
		t.Fatalf("found %d (%v), want only 16308106", n, a.recs.Found)
	}
	if f := a.recs.Found["16308106"]; f.Name != "SBZ" || f.From != "1000" {
		t.Errorf("found entry = %+v", f)
	}
	// 1000 and 971621 are both seeds: two requests, using the documented parameters
	if len(reqs) != 2 || !strings.Contains(reqs[0], "/ajax/user/1000/recommends?userNum=20&workNum=3&isR18=true&lang=en") {
		t.Errorf("requests = %v", reqs)
	}

	// a second run is served from the cache
	reqs = nil
	if n := a.runRecommends(context.Background(), time.Hour, 0, false); n != 0 || len(reqs) != 0 {
		t.Errorf("second run: %d new, %d requests", n, len(reqs))
	}
}

func TestRecommendSeedsAndSnowball(t *testing.T) {
	var reqs []string
	a := recsTestApp(t, &reqs, func(string) (int, string) { return 200, recsBody })
	a.fileIdx.add(&fileAuthor{Name: "Seed", Links: []string{pixivBase + "/users/1000"}})
	a.runRecommends(context.Background(), time.Hour, 0, false)

	// the found account joins the authors file; it is still no seed unless snowballing
	a.fileIdx.add(&fileAuthor{Name: "SBZ", Links: []string{pixivBase + "/users/16308106"}})
	if got := a.recommendSeeds(false); !reflect.DeepEqual(got, []string{"1000"}) {
		t.Errorf("seeds = %v", got)
	}
	if got := a.recommendSeeds(true); !reflect.DeepEqual(got, []string{"1000", "16308106"}) {
		t.Errorf("snowball seeds = %v", got)
	}
}

func TestRunRecommendsLimitAndErrors(t *testing.T) {
	var reqs []string
	a := recsTestApp(t, &reqs, func(id string) (int, string) {
		if id == "1001" {
			return 404, ""
		}
		return 200, recsBody
	})
	for _, id := range []string{"1000", "1001", "1002"} {
		a.fileIdx.add(&fileAuthor{Name: "S" + id, Links: []string{pixivBase + "/users/" + id}})
	}
	a.runRecommends(context.Background(), time.Hour, 2, false) // limit: 1000 and 1001 only
	if len(reqs) != 2 {
		t.Fatalf("requests = %v", reqs)
	}
	if e := a.recs.Users["1001"]; e.Error != "not found" || len(e.IDs) != 0 {
		t.Errorf("404 entry = %+v", e)
	}
	if _, ok := a.recs.Users["1002"]; ok {
		t.Error("1002 is beyond the limit")
	}

	// a server error is not cached and stops the step
	b := recsTestApp(t, &reqs, func(string) (int, string) { return 403, "" })
	b.fileIdx.add(&fileAuthor{Name: "S", Links: []string{pixivBase + "/users/1"}})
	b.runRecommends(context.Background(), time.Hour, 0, false)
	if len(b.recs.Users) != 0 {
		t.Errorf("403 must not be cached: %v", b.recs.Users)
	}
}

func TestRecommendedAccountsBecomeAuthors(t *testing.T) {
	var reqs []string
	a := recsTestApp(t, &reqs, func(string) (int, string) { return 200, recsBody })
	a.fileIdx.add(&fileAuthor{Name: "Seed", Links: []string{pixivBase + "/users/1000"}})
	a.runRecommends(context.Background(), time.Hour, 0, false)
	if got := a.extraAccounts(); !reflect.DeepEqual(got, []string{"16308106", "70382011", "971621"}) {
		t.Fatalf("extra accounts = %v", got)
	}
	// profiles are read by runPixivLinks; here they are in the cache already
	for id, name := range map[string]string{"16308106": "SBZ", "70382011": "Frankme", "971621": "Numb"} {
		a.profileCache[id] = ProfileEntry{Available: true, Name: name, Profile: true}
	}
	if n := a.addKknowAuthors(); n != 3 {
		t.Fatalf("added %d, want 3", n)
	}
	if e, _ := a.fileIdx.find("SBZ"); e == nil || e.Links[0] != pixivBase+"/users/16308106" {
		t.Errorf("entry = %+v", e)
	}
	if n := a.addKknowAuthors(); n != 0 {
		t.Errorf("second add: %d", n)
	}
}
