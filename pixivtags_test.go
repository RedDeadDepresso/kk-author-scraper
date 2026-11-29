package main

import (
	"context"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

const agvFixture = `{"version":1,"langs":["en_us","ja_jp","zh_cn","zh_tw"],
"series":[["Blue Archive","ブルーアーカイブ","蔚蓝档案","蔚藍檔案"],
["Honkai: Star Rail","崩壊：スターレイル","崩坏：星穹铁道","崩壞：星穹鐵道"],
["AIR","AIR","",""],
["","原神","原神","原神"]],
"scores":[1,2,3,4],
"aliases":{"ブルーアーカイブ":0,"bluearchive":0,"蔚蓝档案":0,"崩壊スターレイル":1,"honkaistarrail":1,"air":2,"原神":3,"ai":2}}`

func testAGV(t *testing.T) *agvIndex {
	t.Helper()
	ix, err := parseAGVSeries([]byte(agvFixture))
	if err != nil {
		t.Fatal(err)
	}
	return ix
}

func TestParseAGVSeries(t *testing.T) {
	ix := testAGV(t)
	if idx, ok := ix.lookup("Blue Archive"); !ok || idx != 0 {
		t.Errorf("Blue Archive -> %d %v", idx, ok)
	}
	if idx, ok := ix.lookup("ブルーアーカイブ"); !ok || idx != 0 {
		t.Errorf("Japanese name -> %d %v", idx, ok)
	}
	if idx, ok := ix.lookup("崩壊：スターレイル"); !ok || idx != 1 { // from the series names, not aliases
		t.Errorf("series name -> %d %v", idx, ok)
	}
	if _, ok := ix.lookup("AI"); ok { // two ASCII characters are too short to match
		t.Error("\"AI\" must not match")
	}
	if ix.names[3] != "原神" { // no English name: the first one that exists
		t.Errorf("display name = %q", ix.names[3])
	}
	if _, err := parseAGVSeries([]byte(`{"series":[],"aliases":{}}`)); err == nil {
		t.Error("an empty file must be rejected")
	}
}

const tagsFixture = `{"error":false,"message":"","body":[
{"tag":"ブルーアーカイブ","cnt":"12","tag_translation":{"en":"Blue Archive"}},
{"tag":"Blue Archive","cnt":3},
{"tag":"崩壊:スターレイル","cnt":5},
{"tag":"AIR","cnt":1},
{"tag":"未分類","cnt":40},
{"tag":"","cnt":9}]}`

func TestParsePixivTags(t *testing.T) {
	var r struct {
		Body []byte
	}
	_ = r
	tags, err := parsePixivTags([]byte(`[{"tag":"ブルーアーカイブ","cnt":"12","tag_translation":{"en":"Blue Archive"}},{"tag":"x","cnt":4},{"tag":" "}]`))
	if err != nil {
		t.Fatal(err)
	}
	want := []PixivTag{{Tag: "ブルーアーカイブ", Count: 12, Names: []string{"Blue Archive"}}, {Tag: "x", Count: 4}}
	if !reflect.DeepEqual(tags, want) {
		t.Errorf("got %+v, want %+v", tags, want)
	}
}

func TestMatchAndMerge(t *testing.T) {
	ix := testAGV(t)
	tags := []PixivTag{
		{Tag: "ブルーアーカイブ", Count: 12, Names: []string{"Blue Archive"}}, // one series, counted once
		{Tag: "Blue Archive", Count: 3},
		{Tag: "崩壊:スターレイル", Count: 5},
		{Tag: "AIR", Count: 1},
		{Tag: "未分類", Count: 40},
	}
	hits := ix.match(tags, 1)
	var names []string
	for _, h := range hits {
		names = append(names, h.Name)
	}
	if want := []string{"Blue Archive", "Honkai: Star Rail", "AIR"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("series = %v, want %v", names, want)
	}
	if hits[0].Count != 15 {
		t.Errorf("Blue Archive count = %d, want 15", hits[0].Count)
	}
	// the tag to open on pixiv is the one with the most works, not the series name
	if hits[0].Tag != "ブルーアーカイブ" || hits[1].Tag != "崩壊:スターレイル" {
		t.Errorf("tags = %q, %q", hits[0].Tag, hits[1].Tag)
	}
	if got := ix.match(tags, 5); len(got) != 2 {
		t.Errorf("min 5 works: %d series, want 2", len(got))
	}
	// series the author already has are not repeated, and get the AGV display name
	got := ix.mergeSeries([]string{"Original Thing", "崩壊：スターレイル"}, hits)
	if want := []string{"Original Thing", "Honkai: Star Rail", "Blue Archive", "AIR"}; !reflect.DeepEqual(got, want) {
		t.Errorf("merged = %v, want %v", got, want)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFetchPixivTagsAndApply(t *testing.T) {
	var gotURL string
	a := &App{
		tagCache: map[string]PixivTagsEntry{},
		http: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotURL = r.URL.String()
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tagsFixture)), Header: http.Header{}}, nil
		})},
	}
	e, err := a.fetchPixivTags(context.Background(), "123")
	if err != nil {
		t.Fatal(err)
	}
	if gotURL != "https://www.pixiv.net/ajax/user/123/illusts/tags?all=1&lang=en" {
		t.Errorf("url = %s", gotURL)
	}
	if len(e.Tags) != 5 || a.tagCache["123"].CheckedAt == "" {
		t.Errorf("entry = %+v", e)
	}

	a.agv = testAGV(t)
	rows := []AuthorRow{
		{Name: "a", Series: []string{"Honkai: Star Rail"}, Links: AuthorLinks{Pixiv: "https://www.pixiv.net/users/123"}},
		{Name: "b", Series: []string{}, Links: AuthorLinks{Pixiv: "https://www.pixiv.net/users/999"}}, // never read
		{Name: "c", Series: []string{}}, // no pixiv
	}
	if n := a.applyPixivSeries(rows, 1); n != 1 {
		t.Errorf("changed rows = %d, want 1", n)
	}
	if want := []string{"Honkai: Star Rail", "Blue Archive", "AIR"}; !reflect.DeepEqual(rows[0].Series, want) {
		t.Errorf("series = %v, want %v", rows[0].Series, want)
	}
	if len(rows[1].Series) != 0 || len(rows[2].Series) != 0 {
		t.Errorf("rows without tags changed: %+v %+v", rows[1], rows[2])
	}
}

func TestFetchPixivTagsNotFound(t *testing.T) {
	a := &App{
		tagCache: map[string]PixivTagsEntry{},
		http: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(`{"error":true}`)), Header: http.Header{}}, nil
		})},
	}
	e, err := a.fetchPixivTags(context.Background(), "1")
	if err != nil || e.Error != "not found" || len(e.Tags) != 0 {
		t.Errorf("entry = %+v, err = %v", e, err)
	}
}

func TestSubtitleAndIgnore(t *testing.T) {
	ix, err := parseAGVSeries([]byte(`{"series":[["Blue Archive","ブルーアーカイブ -Blue Archive-","",""],["Turn A Gundam","∀ガンダム","",""]],
"aliases":{"ガンダム":1,"bluearchiveブルーアーカイブ":0}}`))
	if err != nil {
		t.Fatal(err)
	}
	if idx, ok := ix.lookup("ブルーアーカイブ"); !ok || idx != 0 {
		t.Errorf("title part of \"Title -Subtitle-\": %d %v", idx, ok)
	}
	ix.ignore = map[string]bool{normName("ガンダム"): true}
	if _, ok := ix.tagSeries("ガンダム"); ok {
		t.Error("an ignored tag must not match")
	}
	if hits := ix.match([]PixivTag{{Tag: "ガンダム", Count: 9}}, 1); len(hits) != 0 {
		t.Errorf("ignored tag matched: %+v", hits)
	}
}

func TestSeriesInfo(t *testing.T) {
	ix := testAGV(t)
	rows := []AuthorRow{
		{Series: []string{"Blue Archive", "Not In AGV"}},
		{Series: []string{"Blue Archive", "Honkai: Star Rail"}},
	}
	got := ix.seriesInfo(rows)
	if len(got) != 2 || got[0].Name != "Blue Archive" || got[1].Name != "Honkai: Star Rail" {
		t.Fatalf("got %+v", got)
	}
	ba := got[0]
	want := map[string]string{"en_us": "Blue Archive", "ja_jp": "ブルーアーカイブ", "zh_cn": "蔚蓝档案", "zh_tw": "蔚藍檔案"}
	if !reflect.DeepEqual(ba.Names, want) {
		t.Errorf("names = %v, want %v", ba.Names, want)
	}
	// "bluearchive" is the name itself; "ブルーアーカイブ" is listed in names: neither repeats
	if len(ba.Aliases) != 0 {
		t.Errorf("aliases = %v, want none", ba.Aliases)
	}
	if hsr := got[1]; len(hsr.Aliases) != 0 || len(hsr.Names) != 4 {
		t.Errorf("hsr = %+v", hsr)
	}
}

func TestSeriesInfoSkipsMissingLanguages(t *testing.T) {
	ix := testAGV(t) // series 3 has no English name, series 2 no Chinese ones
	got := ix.seriesInfo([]AuthorRow{{Series: []string{"AIR", "原神"}}})
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	if want := map[string]string{"en_us": "AIR", "ja_jp": "AIR"}; !reflect.DeepEqual(got[0].Names, want) {
		t.Errorf("AIR names = %v, want %v", got[0].Names, want)
	}
	if _, ok := got[1].Names["en_us"]; ok {
		t.Errorf("原神 must have no en_us name: %v", got[1].Names)
	}
}

func TestApplyPixivSeriesSeriesTags(t *testing.T) {
	a := &App{agv: testAGV(t), tagCache: map[string]PixivTagsEntry{
		"123": {Tags: []PixivTag{{Tag: "ブルーアーカイブ", Count: 4}, {Tag: "未分類", Count: 9}}},
	}}
	rows := []AuthorRow{
		{Name: "A", Series: []string{}, Links: AuthorLinks{Pixiv: "https://www.pixiv.net/users/123"}},
		{Name: "B", Series: []string{"Blue Archive"}},
	}
	a.applyPixivSeries(rows, 1)
	if got := rows[0].SeriesTags["Blue Archive"]; got != "ブルーアーカイブ" {
		t.Errorf("SeriesTags = %v", rows[0].SeriesTags)
	}
	if rows[1].SeriesTags != nil {
		t.Errorf("author without pixiv tags got SeriesTags %v", rows[1].SeriesTags)
	}
}
