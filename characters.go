package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// This file adds the characters found in the pixiv tags of an account to the "characters"
// field of authors.json, and writes characters.json, which tells the site every name of those
// characters. It builds on the series of pixivtags.go.
//
// Two indices know the characters: AGV (every series and character of anime, games, ...) and
// gacha (the characters of the gacha games the authors draw most, which AGV lacks). Both are
// downloaded and merged into one agvIndex: the series of gacha join the series of AGV (a
// series both have, such as "Genshin Impact", stays one), and the characters of gacha join the
// characters of AGV. That makes the former agv_series.json of the AGV scraper unnecessary.
//
// A pixiv tag names a character when its normalized text (or one of the translations pixiv
// gives for it) is a name of the character. Many characters share a name ("Sakura"), so a name
// only counts when
//   - it is a name of a character of one of the series the author is known to draw (the series
//     of koikatsucards posts and the series found in the pixiv tags): the author is anchored; or
//   - it is the name of exactly one character, a well-known one, and long enough not to be a
//     common word.
// Words that are also character names and still slip through ("牛娘") go on the hand-edited
// list config/character_tag_ignore.json.

const (
	agvIndexURL   = "https://reddeaddepresso.github.io/agv-scraper/indices/agv.json"
	gachaIndexURL = "https://reddeaddepresso.github.io/gacha-scraper/indices/gacha.json"
)

const (
	// A name outside the series of the author must belong to one character, whose score
	// (AGV's measure of popularity) is at least this and whose normalized name has at least
	// charUnanchoredMinLen letters: a short or obscure name is too often a common word.
	charUnanchoredMinScore = 50
	charUnanchoredMinLen   = 4
)

// ---------------------------------------------------------------------------
// The files
// ---------------------------------------------------------------------------

// agvChar is one entry of "chars" in agv.json: [names, series, score, ...]. The names come
// in the order of the file's langs and the series are indexes into its series; the entries
// after the score are not used.
type agvChar struct {
	Names  []string
	Series []int
	Score  int
}

func (c *agvChar) UnmarshalJSON(b []byte) error {
	var parts []json.RawMessage
	if err := json.Unmarshal(b, &parts); err != nil {
		return err
	}
	if len(parts) > 0 {
		if err := json.Unmarshal(parts[0], &c.Names); err != nil {
			return err
		}
	}
	if len(parts) > 1 {
		if err := json.Unmarshal(parts[1], &c.Series); err != nil {
			return err
		}
	}
	if len(parts) > 2 {
		_ = json.Unmarshal(parts[2], &c.Score)
	}
	return nil
}

// gachaFile is gacha.json. Its series and characters name themselves by language code, and
// the characters point at its series by index.
type gachaFile struct {
	Series []struct {
		Title   map[string]string `json:"title"`
		Aliases []string          `json:"aliases"`
	} `json:"series"`
	Chars []struct {
		Name    map[string]string `json:"name"`
		Series  []int             `json:"series"`
		Score   int               `json:"score"`
		Aliases []string          `json:"aliases"`
	} `json:"chars"`
}

func parseGacha(b []byte) (*gachaFile, error) {
	var g gachaFile
	if err := json.Unmarshal(b, &g); err != nil {
		return nil, err
	}
	if len(g.Series) == 0 || len(g.Chars) == 0 {
		return nil, fmt.Errorf("gacha file has no series or no characters")
	}
	return &g, nil
}

// ---------------------------------------------------------------------------
// The merged index
// ---------------------------------------------------------------------------

// charInfo is a character of the merged index.
type charInfo struct {
	names  []string          // the name in each language, as the index's langs; "" when it has none
	extra  map[string]string // names in other languages (ko_kr, ru_ru), mostly nil
	series []int             // indexes into the index's series
	score  int
}

// loadAGVChars reads the characters of agv.json (none when the file has none).
func (ix *agvIndex) loadAGVChars(f *agvFile) {
	ix.chars = make([]charInfo, len(f.Chars))
	for i, c := range f.Chars {
		ci := charInfo{score: c.Score, names: make([]string, len(ix.langs))}
		for j := range ci.names {
			if j < len(c.Names) {
				ci.names[j] = strings.TrimSpace(c.Names[j])
			}
		}
		for _, s := range c.Series {
			if s >= 0 && s < len(ix.names) {
				ci.series = append(ci.series, s)
			}
		}
		ix.chars[i] = ci
	}
	for k, list := range f.Names {
		valid := list[:0]
		for _, c := range list {
			if c >= 0 && c < len(ix.chars) {
				valid = append(valid, c)
			}
		}
		if len(valid) > 0 {
			ix.charNames[k] = valid
		}
	}
}

// addCharName makes k (a normalized name) a name of character c.
func (ix *agvIndex) addCharName(k string, c int) {
	for _, have := range ix.charNames[k] {
		if have == c {
			return
		}
	}
	ix.charNames[k] = append(ix.charNames[k], c)
}

func sharesSeries(a, b []int) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

// addGacha merges the series and characters of gacha.json into the index.
//
// A series with the same English name as one the index has is that series (it gets the
// names and aliases gacha adds); the others are appended. A character of gacha that has a
// name of a character of AGV in a series they share is that character; the others are
// appended.
func (ix *agvIndex) addGacha(g *gachaFile) {
	byNorm := map[string]int{}
	for i, n := range ix.names {
		if k := normName(n); k != "" {
			if _, ok := byNorm[k]; !ok {
				byNorm[k] = i
			}
		}
	}

	firstSeries := len(ix.names)
	seriesOf := make([]int, len(g.Series))
	for gi, s := range g.Series {
		title := s.Title["en_us"]
		if title == "" {
			title = s.Title["ja_jp"]
		}
		idx, ok := byNorm[normName(title)]
		if ok {
			for j, lang := range ix.langs { // fill the names the series lacks
				if ix.langNames[idx][j] == "" && strings.TrimSpace(s.Title[lang]) != "" {
					ix.langNames[idx][j] = strings.TrimSpace(s.Title[lang])
				}
			}
			if ix.names[idx] == "" {
				ix.names[idx] = title
			}
		} else {
			names := make([]string, len(ix.langs))
			for j, lang := range ix.langs {
				names[j] = s.Title[lang]
			}
			if strings.TrimSpace(strings.Join(names, "")) == "" {
				seriesOf[gi] = -1
				continue
			}
			idx = ix.addSeries(names)
			if k := normName(ix.names[idx]); k != "" {
				byNorm[k] = idx
			}
		}
		seriesOf[gi] = idx
		langs := make([]string, 0, len(s.Title))
		for lang := range s.Title {
			langs = append(langs, lang)
		}
		sort.Strings(langs)
		for _, lang := range langs {
			ix.put(s.Title[lang], idx)
		}
		for _, alias := range s.Aliases {
			ix.put(alias, idx)
		}
	}
	ix.indexSeries(firstSeries)
	ix.rebuildByIdx()

	firstChar := len(ix.chars)
	for _, c := range g.Chars {
		var series []int
		for _, s := range c.Series {
			if s >= 0 && s < len(seriesOf) && seriesOf[s] >= 0 {
				series = append(series, seriesOf[s])
			}
		}
		langs := make([]string, 0, len(c.Name))
		for lang := range c.Name {
			langs = append(langs, lang)
		}
		sort.Strings(langs)
		var nameKeys []string // the names themselves
		for _, lang := range langs {
			if k := normName(c.Name[lang]); k != "" {
				nameKeys = append(nameKeys, k)
			}
		}

		idx := -1
		for _, k := range nameKeys {
			for _, have := range ix.charNames[k] {
				if have < firstChar && sharesSeries(ix.chars[have].series, series) {
					idx = have
					break
				}
			}
			if idx >= 0 {
				break
			}
		}
		if idx < 0 {
			ci := charInfo{score: c.Score, series: series, names: make([]string, len(ix.langs))}
			for _, lang := range langs {
				name := strings.TrimSpace(c.Name[lang])
				if name == "" {
					continue
				}
				if j := indexOf(ix.langs, lang); j >= 0 {
					ci.names[j] = name
				} else {
					if ci.extra == nil {
						ci.extra = map[string]string{}
					}
					ci.extra[lang] = name
				}
			}
			ix.chars = append(ix.chars, ci)
			idx = len(ix.chars) - 1
		} else {
			ci := &ix.chars[idx]
			ci.score = max(ci.score, c.Score)
			for _, s := range series {
				if !sharesSeries(ci.series, []int{s}) {
					ci.series = append(ci.series, s)
				}
			}
			for _, lang := range langs {
				name := strings.TrimSpace(c.Name[lang])
				if name == "" {
					continue
				}
				if j := indexOf(ix.langs, lang); j >= 0 {
					if ci.names[j] == "" {
						ci.names[j] = name
					}
				} else {
					if ci.extra == nil {
						ci.extra = map[string]string{}
					}
					if ci.extra[lang] == "" {
						ci.extra[lang] = name
					}
				}
			}
		}

		for _, k := range nameKeys {
			if usableAlias(k) {
				ix.addCharName(k, idx)
			}
		}
		for _, alias := range c.Aliases {
			if k := normName(alias); usableAlias(k) {
				ix.addCharName(k, idx)
			}
		}
	}
}

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}

// charLabel is the name of a character used to identify it: its English name, else the
// first name it has (Japanese, Chinese, ...).
func (ix *agvIndex) charLabel(c int) string {
	ci := ix.chars[c]
	for _, n := range ci.names {
		if n != "" {
			return n
		}
	}
	langs := make([]string, 0, len(ci.extra))
	for lang := range ci.extra {
		langs = append(langs, lang)
	}
	sort.Strings(langs)
	for _, lang := range langs {
		if ci.extra[lang] != "" {
			return ci.extra[lang]
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// Loading
// ---------------------------------------------------------------------------

// agvSources says where the two indices come from: a local file when given, else the URL.
type agvSources struct {
	AGVURL, AGVFile     string
	GachaURL, GachaFile string
}

// loadAGV reads the AGV and gacha indices (downloads are cached on disk like the other
// ones) and merges them. One of the two may be missing: the series and characters of the
// other are used alone. Both missing is an error.
func (a *App) loadAGV(ctx context.Context, src agvSources, cacheDir string, maxAge time.Duration) (*agvIndex, error) {
	read := func(label, url, file string) ([]byte, error) {
		if file != "" {
			return os.ReadFile(file)
		}
		return a.fetchCached(ctx, label, url, filepath.Join(cacheDir, label), maxAge, func(b []byte) error {
			if !json.Valid(b) {
				return fmt.Errorf("%s: not JSON", label)
			}
			return nil
		})
	}

	var ix *agvIndex
	agvBody, agvErr := read("agv.json", src.AGVURL, src.AGVFile)
	if agvErr == nil {
		ix, agvErr = parseAGVSeries(agvBody)
	}
	if agvErr != nil {
		log.Printf("warning: agv index unavailable: %v", agvErr)
	}

	gachaBody, gachaErr := read("gacha.json", src.GachaURL, src.GachaFile)
	var g *gachaFile
	if gachaErr == nil {
		g, gachaErr = parseGacha(gachaBody)
	}
	if gachaErr != nil {
		log.Printf("warning: gacha index unavailable: %v", gachaErr)
	}

	if ix == nil && g == nil {
		return nil, fmt.Errorf("agv: %v; gacha: %v", agvErr, gachaErr)
	}
	if ix == nil {
		ix = newAGVIndex(nil)
	}
	if g != nil {
		ix.addGacha(g)
	}
	return ix, nil
}

// ---------------------------------------------------------------------------
// Matching tags to characters
// ---------------------------------------------------------------------------

// charHit is a character found among the tags of an account.
type charHit struct {
	Idx   int
	Count int    // works tagged, over the tags that name the character
	Tag   string // the pixiv tag with the most works among those naming the character
}

// tagChar returns the character a name (a pixiv tag or one of its translations) stands for.
// anchors are the series the author is known to draw.
func (ix *agvIndex) tagChar(name string, anchors map[int]bool) (int, bool) {
	if ix == nil {
		return 0, false
	}
	key := normName(name)
	if !usableAlias(key) || ix.ignore[key] || ix.charIgnore[key] {
		return 0, false
	}
	cands := ix.charNames[key]
	if len(cands) == 0 {
		return 0, false
	}
	// Among the characters of the author's series, the best known one.
	best := -1
	for _, c := range cands {
		anchored := false
		for _, s := range ix.chars[c].series {
			if anchors[s] {
				anchored = true
				break
			}
		}
		if !anchored {
			continue
		}
		if best < 0 || ix.chars[c].score > ix.chars[best].score || (ix.chars[c].score == ix.chars[best].score && c < best) {
			best = c
		}
	}
	if best >= 0 {
		return best, true
	}
	// Outside them only a name of one well-known character that is no series counts.
	if len(cands) != 1 || ix.chars[cands[0]].score < charUnanchoredMinScore || utf8.RuneCountInString(key) < charUnanchoredMinLen {
		return 0, false
	}
	if _, isSeries := ix.alias[key]; isSeries {
		return 0, false
	}
	return cands[0], true
}

// matchChars returns the characters the tags name, most works first. A tag counts once per
// character (the tag and its translation may both name it); tags used on fewer than minCount
// works are ignored.
func (ix *agvIndex) matchChars(tags []PixivTag, minCount int, anchors map[int]bool) []charHit {
	if ix == nil || len(ix.chars) == 0 {
		return nil
	}
	counts := map[int]int{}
	bestTag := map[int]PixivTag{}
	for _, t := range tags {
		if t.Count < minCount {
			continue
		}
		hit := map[int]bool{}
		for _, name := range append([]string{t.Tag}, t.Names...) {
			if c, ok := ix.tagChar(name, anchors); ok {
				hit[c] = true
			}
		}
		for c := range hit {
			counts[c] += t.Count
			if b, ok := bestTag[c]; !ok || t.Count > b.Count {
				bestTag[c] = t
			}
		}
	}
	out := make([]charHit, 0, len(counts))
	for c, n := range counts {
		out = append(out, charHit{Idx: c, Count: n, Tag: bestTag[c].Tag})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Idx < out[j].Idx
	})
	return out
}

// seriesAnchors returns the indexes of the series a list of series names stands for.
func (ix *agvIndex) seriesAnchors(series []string) map[int]bool {
	out := map[int]bool{}
	for _, s := range series {
		if idx, ok := ix.lookup(s); ok {
			out[idx] = true
		}
	}
	return out
}

// charSeriesName is the name of the first series of a character (as the series field of
// authors.json names it), "" when it has none.
func (ix *agvIndex) charSeriesName(c int) string {
	for _, s := range ix.chars[c].series {
		if s >= 0 && s < len(ix.names) && ix.names[s] != "" {
			return ix.names[s]
		}
	}
	return ""
}

// charKeys names the characters that are used, each with a name of its own: its label,
// followed by its series when another used character has the same label, and by its index
// when that is not enough either. The result is the name used in the characters field of
// authors.json.
func (ix *agvIndex) charKeys(used map[int]bool) map[int]string {
	ids := make([]int, 0, len(used))
	for c := range used {
		ids = append(ids, c)
	}
	sort.Ints(ids)
	keys := map[int]string{}
	byLabel := map[string][]int{}
	for _, c := range ids {
		if label := ix.charLabel(c); label != "" {
			keys[c] = label
			byLabel[label] = append(byLabel[label], c)
		}
	}
	for _, group := range byLabel {
		if len(group) < 2 {
			continue
		}
		for _, c := range group {
			if s := ix.charSeriesName(c); s != "" {
				keys[c] = keys[c] + " (" + s + ")"
			}
		}
	}
	taken := map[string]int{}
	for _, c := range ids {
		if k, ok := keys[c]; ok {
			taken[k]++
		}
	}
	for _, c := range ids {
		if k, ok := keys[c]; ok && taken[k] > 1 {
			keys[c] = fmt.Sprintf("%s #%d", k, c)
		}
	}
	return keys
}

// applyPixivCharacters sets the characters of every row from the pixiv tags of its account
// (minCount: the least works a tag must be used on; maxPerAuthor: the most characters an
// author gets, the ones with the most works first; 0 for no limit). It must run after
// applyPixivSeries: the series of the rows anchor the match. It returns how many rows got
// characters and remembers the names it gave in a.charKeys for characterInfo.
func (a *App) applyPixivCharacters(rows []AuthorRow, minCount, maxPerAuthor int) int {
	a.charKeys = nil
	if !a.charsOn || a.agv == nil || len(a.agv.chars) == 0 {
		return 0
	}
	ix := a.agv
	hits := make([][]charHit, len(rows))
	used := map[int]bool{}
	for i := range rows {
		rows[i].Characters = nil // derived again from the tags below
		rows[i].CharacterTags = nil
		id := pixivIDOfRow(&rows[i])
		e, ok := a.tagCache[id]
		if id == "" || !ok || len(e.Tags) == 0 {
			continue
		}
		h := ix.matchChars(e.Tags, minCount, ix.seriesAnchors(rows[i].Series))
		if maxPerAuthor > 0 && len(h) > maxPerAuthor {
			h = h[:maxPerAuthor]
		}
		hits[i] = h
		for _, x := range h {
			used[x.Idx] = true
		}
	}
	keys := ix.charKeys(used)
	a.charKeys = map[string]int{}
	changed := 0
	for i, h := range hits {
		for _, x := range h {
			key, ok := keys[x.Idx]
			if !ok {
				continue
			}
			a.charKeys[key] = x.Idx
			rows[i].Characters = append(rows[i].Characters, key)
			if x.Tag != "" {
				if rows[i].CharacterTags == nil {
					rows[i].CharacterTags = map[string]string{}
				}
				rows[i].CharacterTags[key] = x.Tag
			}
		}
		if len(rows[i].Characters) > 0 {
			changed++
		}
	}
	return changed
}

// ---------------------------------------------------------------------------
// characters.json
// ---------------------------------------------------------------------------

// CharacterInfo is one entry of characters.json: what the site needs to show a character in
// the language of the visitor and to find it by a name in another language or by an alias.
type CharacterInfo struct {
	Name    string            `json:"name"`             // the name used in the characters field of authors.json
	Names   map[string]string `json:"names"`            // the name by language code ("ja_jp": ...); only languages it has
	Series  string            `json:"series,omitempty"` // its series, as named in the series field of authors.json
	Aliases []string          `json:"aliases"`          // other normalized names that mean it (see normName)
}

// characterInfo lists, for every character the rows use (named in keys, see
// applyPixivCharacters), its names, series and aliases.
func (ix *agvIndex) characterInfo(rows []AuthorRow, keys map[string]int) []CharacterInfo {
	used := map[string]bool{}
	for _, r := range rows {
		for _, k := range r.Characters {
			used[k] = true
		}
	}
	byChar := map[int]string{}
	for k := range used {
		if c, ok := keys[k]; ok {
			byChar[c] = k
		}
	}
	// the normalized names of the used characters, found in one pass over all names
	names := map[int][]string{}
	for k, list := range ix.charNames {
		for _, c := range list {
			if _, ok := byChar[c]; ok {
				names[c] = append(names[c], k)
			}
		}
	}
	out := make([]CharacterInfo, 0, len(byChar))
	for c, key := range byChar {
		ci := ix.chars[c]
		info := CharacterInfo{Name: key, Names: map[string]string{}, Series: ix.charSeriesName(c), Aliases: []string{}}
		known := map[string]bool{normName(key): true}
		for j, n := range ci.names {
			if n != "" {
				info.Names[ix.langs[j]] = n
				known[normName(n)] = true
			}
		}
		for lang, n := range ci.extra {
			info.Names[lang] = n
			known[normName(n)] = true
		}
		sort.Strings(names[c])
		for _, k := range names[c] {
			if !known[k] {
				known[k] = true
				info.Aliases = append(info.Aliases, k)
			}
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
