package main

import (
	"reflect"
	"testing"
)

const agvCharFixture = `{"version":1,"langs":["en_us","ja_jp","zh_cn","zh_tw"],
"series":[["Genshin Impact","原神","原神","原神"],["Tiny Show","ちいさな番組","",""]],
"aliases":{"genshinimpact":0,"原神":0,"tinyshow":1},
"chars":[
 [["Hu Tao","胡桃","胡桃","胡桃"],[0],500,1,1],
 [["Sakura","桜","",""],[1],5],
 [["Cow Girl","牛娘","",""],[1],96],
 [["Famous Nobody","有名人","",""],[1],900]],
"names":{"hutao":[0],"胡桃":[0],"sakura":[1],"桜":[1],"cowgirl":[2],"牛娘":[2],"famousnobody":[3],"有名人":[3]}}`

const gachaFixture = `{"version":1,
"series":[
 {"title":{"en_us":"Genshin Impact","ja_jp":"原神","ko_kr":"원신"},"aliases":["Genshin"]},
 {"title":{"en_us":"Blue Archive","ja_jp":"ブルーアーカイブ","zh_cn":"蔚蓝档案"},"aliases":["BA"]}],
"chars":[
 {"name":{"en_us":"Hu Tao","ja_jp":"胡桃","ko_kr":"후타오"},"series":[0],"score":900,"aliases":["フータオ"]},
 {"name":{"en_us":"Sakura","ja_jp":"サクラ"},"series":[1],"score":300,"aliases":[]},
 {"name":{"en_us":"Hoshino","ja_jp":"小鳥遊ホシノ"},"series":[1],"score":800,"aliases":["ホシノ"]}]}`

func testMerged(t *testing.T) *agvIndex {
	t.Helper()
	ix, err := parseAGVSeries([]byte(agvCharFixture))
	if err != nil {
		t.Fatal(err)
	}
	g, err := parseGacha([]byte(gachaFixture))
	if err != nil {
		t.Fatal(err)
	}
	ix.addGacha(g)
	return ix
}

func TestAddGachaMergesSeriesAndCharacters(t *testing.T) {
	ix := testMerged(t)
	if len(ix.names) != 3 || ix.names[2] != "Blue Archive" {
		t.Fatalf("series = %v, want Genshin joined and Blue Archive appended", ix.names)
	}
	if idx, ok := ix.lookup("Genshin"); !ok || idx != 0 { // a gacha alias of a series both have
		t.Errorf("Genshin -> %d %v", idx, ok)
	}
	if idx, ok := ix.lookup("원신"); !ok || idx != 0 {
		t.Errorf("Korean title -> %d %v", idx, ok)
	}
	if idx, ok := ix.lookup("ブルーアーカイブ"); !ok || idx != 2 {
		t.Errorf("Blue Archive -> %d %v", idx, ok)
	}
	if ix.byName["Blue Archive"] != 2 || ix.langNames[2][2] != "蔚蓝档案" {
		t.Errorf("appended series: byName %v langNames %v", ix.byName, ix.langNames[2])
	}
	// Hu Tao is the AGV character with more names; the other Sakura (another series) is new
	if len(ix.chars) != 6 {
		t.Fatalf("%d characters, want 6 (Hu Tao merged)", len(ix.chars))
	}
	hu := ix.chars[0]
	if hu.score != 900 || hu.extra["ko_kr"] != "후타오" {
		t.Errorf("merged Hu Tao = %+v", hu)
	}
	if got := ix.charNames["フータオ"]; !reflect.DeepEqual(got, []int{0}) {
		t.Errorf("alias フータオ -> %v", got)
	}
	if got := ix.charNames["sakura"]; len(got) != 2 {
		t.Errorf("sakura -> %v, want both Sakuras", got)
	}
}

func TestTagCharAnchoring(t *testing.T) {
	ix := testMerged(t)
	genshin := map[int]bool{0: true}
	ba := map[int]bool{2: true}
	if c, ok := ix.tagChar("胡桃", genshin); !ok || c != 0 {
		t.Errorf("anchored Hu Tao: %d %v", c, ok)
	}
	// "Sakura" is two characters: the author's series decides
	if c, ok := ix.tagChar("sakura", ba); !ok || ix.charSeriesName(c) != "Blue Archive" {
		t.Errorf("Sakura of Blue Archive: %d %v", c, ok)
	}
	if _, ok := ix.tagChar("sakura", nil); ok {
		t.Error("an ambiguous name without series must not match")
	}
	// outside the author's series: one famous character with a long name counts ...
	if c, ok := ix.tagChar("有名人", nil); ok {
		t.Errorf("a 3 letter name must not match unanchored, got %d", c)
	}
	if c, ok := ix.tagChar("Famous Nobody", nil); !ok || c != 3 {
		t.Errorf("famous unique name: %d %v", c, ok)
	}
	// ... an obscure one or a series name does not
	if _, ok := ix.tagChar("Hoshino", nil); !ok {
		t.Error("Hoshino (score 800, one character) must match")
	}
	// a common word that is a character too gets through the score: the ignore list stops it
	if _, ok := ix.tagChar("Cow Girl", nil); !ok {
		t.Error("Cow Girl (score 96, one character) matches unless ignored")
	}
	ix.charIgnore = map[string]bool{normName("牛娘"): true}
	if _, ok := ix.tagChar("牛娘", nil); ok {
		t.Error("an ignored common word must not match")
	}
	ix.charIgnore = map[string]bool{normName("Famous Nobody"): true}
	if _, ok := ix.tagChar("Famous Nobody", genshin); ok {
		t.Error("an ignored tag must not match")
	}
}

func TestMatchCharsAndKeys(t *testing.T) {
	ix := testMerged(t)
	tags := []PixivTag{
		{Tag: "胡桃", Count: 5, Names: []string{"Hu Tao"}}, // counted once
		{Tag: "フータオ", Count: 2},
		{Tag: "原神", Count: 9},
		{Tag: "桜", Count: 1}, // below the minimum
		{Tag: "小鳥遊ホシノ", Count: 4},
	}
	hits := ix.matchChars(tags, 2, ix.seriesAnchors([]string{"Genshin Impact", "Blue Archive"}))
	if len(hits) != 2 || hits[0].Idx != 0 || hits[0].Count != 7 || hits[0].Tag != "胡桃" {
		t.Fatalf("hits = %+v", hits)
	}
	keys := ix.charKeys(map[int]bool{0: true, 4: true, 5: true})
	if keys[0] != "Hu Tao" {
		t.Errorf("keys = %v", keys)
	}
	// two used characters called Sakura get their series
	keys = ix.charKeys(map[int]bool{1: true, 4: true})
	if keys[1] != "Sakura (Tiny Show)" || keys[4] != "Sakura (Blue Archive)" {
		t.Errorf("keys = %v", keys)
	}
}

func TestApplyPixivCharactersAndInfo(t *testing.T) {
	a := &App{agv: testMerged(t), charsOn: true, tagCache: map[string]PixivTagsEntry{
		"1": {Tags: []PixivTag{{Tag: "胡桃", Count: 6}, {Tag: "小鳥遊ホシノ", Count: 3}, {Tag: "x", Count: 1}}},
	}}
	rows := []AuthorRow{
		{Name: "A", Series: []string{"Genshin Impact"}, Links: AuthorLinks{Pixiv: "https://www.pixiv.net/users/1"}},
		{Name: "B", Series: []string{}},
	}
	if n := a.applyPixivCharacters(rows, 3, 0); n != 1 {
		t.Fatalf("changed = %d", n)
	}
	// Hoshino is unanchored but famous and unique: found too
	if want := []string{"Hu Tao", "Hoshino"}; !reflect.DeepEqual(rows[0].Characters, want) {
		t.Errorf("characters = %v, want %v", rows[0].Characters, want)
	}
	if rows[0].CharacterTags["Hu Tao"] != "胡桃" || rows[1].Characters != nil {
		t.Errorf("tags = %v, row B = %+v", rows[0].CharacterTags, rows[1])
	}
	if n := a.applyPixivCharacters(rows, 3, 1); n != 1 || len(rows[0].Characters) != 1 {
		t.Errorf("max 1: %v", rows[0].Characters)
	}
	a.charsOn = false
	if a.applyPixivCharacters(rows, 3, 0); rows[0].Characters != nil && a.charKeys != nil {
		t.Error("characters off must change nothing")
	}
	a.charsOn = true
	a.applyPixivCharacters(rows, 3, 0)
	infos := a.agv.characterInfo(rows, a.charKeys)
	if len(infos) != 2 || infos[0].Name != "Hoshino" || infos[1].Name != "Hu Tao" {
		t.Fatalf("infos = %+v", infos)
	}
	hu := infos[1]
	if hu.Series != "Genshin Impact" || hu.Names["ko_kr"] != "후타오" || hu.Names["ja_jp"] != "胡桃" {
		t.Errorf("Hu Tao info = %+v", hu)
	}
	if !reflect.DeepEqual(hu.Aliases, []string{"フータオ"}) { // the names themselves are not repeated
		t.Errorf("aliases = %v", hu.Aliases)
	}
}
