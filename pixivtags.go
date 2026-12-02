package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// This file adds series found in the tags of a pixiv account to the "series" field of
// authors.json. The tags come from pixiv's /ajax/user/<id>/illusts/tags endpoint and are
// matched against the series of the AGV and gacha indices (see characters.go, which loads
// and merges them), which know every series under its English, Japanese and Chinese names.
// A tag such as "ブルーアーカイブ" or "Blue Archive" then becomes the series "Blue Archive".
// Series that the koikatsucards posts of an author already gave are kept, and the new ones
// are added after them. Characters are matched the same way in characters.go.

// ---------------------------------------------------------------------------
// AGV series index
// ---------------------------------------------------------------------------

// agvIndex finds a series by any of its names. The keys are normalized with normName.
type agvIndex struct {
	names []string       // display name of each series (English when it has one)
	alias map[string]int // normalized name -> index in names

	// ignore holds normalized tags that never count as a series: a tag too generic to name
	// one ("ガンダム" is a franchise, not a series). See config/series_tag_ignore.json.
	ignore map[string]bool

	langs     []string       // language codes of the file ("en_us", "ja_jp", ...)
	langNames [][]string     // the name of each series in each language, as langs; "" when it has none
	byName    map[string]int // display name -> series (the lowest index when several share it)
	byIdx     [][]string     // normalized names and aliases of each series
	rows      [][]string     // the names of each series as the file gives them, in the order of langs

	// Characters of the AGV and gacha indices (characters.go). Their series are indexes into
	// names.
	chars      []charInfo
	charNames  map[string][]int // normalized name or alias -> characters
	charIgnore map[string]bool  // normalized tags that never count as a character
}

// subtitleRe splits a name written as "Title -Subtitle-" (as in "ブルーアーカイブ -Blue Archive-"),
// where each part alone is also a name people tag with.
var subtitleRe = regexp.MustCompile(`^(.+?)\s+[-–—]\s*(.+?)\s*[-–—]$`)

// agvFile is agv.json: series[i] is the names of series i in the order of langs, aliases maps
// a normalized name to the index of its series. chars[i] is [names in the order of langs,
// series, score, ...] and names maps a normalized name to the characters that have it (both
// are only read for the characters, see characters.go).
type agvFile struct {
	Langs   []string         `json:"langs"`
	Series  [][]string       `json:"series"`
	Aliases map[string]int   `json:"aliases"`
	Chars   []agvChar        `json:"chars"`
	Names   map[string][]int `json:"names"`
}

// usableAlias drops keys that would match far too much: a normalized name of one or two
// ASCII characters ("x", "ai") or a single CJK character.
func usableAlias(key string) bool {
	if key == "" {
		return false
	}
	ascii := true
	for _, r := range key {
		if r > unicode.MaxASCII {
			ascii = false
			break
		}
	}
	n := len([]rune(key))
	if ascii {
		return n >= 3
	}
	return n >= 2
}

func parseAGVSeries(b []byte) (*agvIndex, error) {
	var f agvFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	if len(f.Series) == 0 || len(f.Aliases) == 0 {
		return nil, fmt.Errorf("agv series file has no series or no aliases")
	}
	ix := newAGVIndex(f.Langs)
	for _, names := range f.Series {
		ix.addSeries(names)
	}
	keys := make([]string, 0, len(f.Aliases))
	for k := range f.Aliases {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		ix.put(k, f.Aliases[k])
	}
	ix.indexSeries(0)
	ix.rebuildByIdx()
	ix.loadAGVChars(&f)
	return ix, nil
}

// newAGVIndex returns an index without series; langs defaults to the languages of AGV.
func newAGVIndex(langs []string) *agvIndex {
	if len(langs) == 0 {
		langs = []string{"en_us", "ja_jp", "zh_cn", "zh_tw"}
	}
	return &agvIndex{
		alias:     map[string]int{},
		byName:    map[string]int{},
		langs:     langs,
		charNames: map[string][]int{},
	}
}

// addSeries appends a series and returns its index. Its display name is the first name that
// is not empty (English when it has one).
func (ix *agvIndex) addSeries(names []string) int {
	row := make([]string, len(ix.langs))
	for j := range row {
		if j < len(names) {
			row[j] = strings.TrimSpace(names[j])
		}
	}
	display := ""
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" {
			display = n
			break
		}
	}
	ix.rows = append(ix.rows, names)
	ix.langNames = append(ix.langNames, row)
	ix.names = append(ix.names, display)
	return len(ix.names) - 1
}

// put makes raw a name of series idx. A name that is too short to match, or that belongs
// to a series already, is skipped: a shared name goes to the lower index.
func (ix *agvIndex) put(raw string, idx int) {
	k := normName(raw)
	if !usableAlias(k) || idx < 0 || idx >= len(ix.names) || ix.names[idx] == "" {
		return
	}
	if old, ok := ix.alias[k]; !ok || idx < old {
		ix.alias[k] = idx
	}
}

// indexSeries registers the names of the series from index `from` on: the names themselves
// (in case the aliases lack one), their display name, and the parts of "Title -Subtitle-"
// names, each of which is a name of its own unless a name already has it.
func (ix *agvIndex) indexSeries(from int) {
	for i := from; i < len(ix.rows); i++ {
		for _, n := range ix.rows[i] {
			if k := normName(n); usableAlias(k) {
				if _, ok := ix.alias[k]; !ok {
					ix.put(n, i)
				}
			}
		}
	}
	for i := from; i < len(ix.names); i++ {
		if n := ix.names[i]; n != "" {
			if _, ok := ix.byName[n]; !ok {
				ix.byName[n] = i
			}
		}
	}
	for i := from; i < len(ix.rows); i++ {
		for _, n := range ix.rows[i] {
			if m := subtitleRe.FindStringSubmatch(strings.TrimSpace(n)); m != nil {
				for _, part := range m[1:] {
					if k := normName(part); usableAlias(k) {
						if _, ok := ix.alias[k]; !ok {
							ix.put(part, i)
						}
					}
				}
			}
		}
	}
}

// rebuildByIdx lists the normalized names of every series again (after names were added).
func (ix *agvIndex) rebuildByIdx() {
	ix.byIdx = make([][]string, len(ix.names))
	for k, idx := range ix.alias {
		ix.byIdx[idx] = append(ix.byIdx[idx], k)
	}
	for i := range ix.byIdx {
		sort.Strings(ix.byIdx[i])
	}
}

// loadSeriesTagIgnore reads the hand-edited list of tags that are never a series (a JSON
// list of strings). A missing file is not an error.
func loadSeriesTagIgnore(path string) (map[string]bool, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var list []string
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	out := map[string]bool{}
	for _, t := range list {
		if k := normName(t); k != "" {
			out[k] = true
		}
	}
	return out, nil
}

// lookup returns the series a name (a pixiv tag, a series name) belongs to.
func (ix *agvIndex) lookup(name string) (int, bool) {
	if ix == nil {
		return 0, false
	}
	idx, ok := ix.alias[normName(name)]
	return idx, ok
}

// tagSeries is lookup for a pixiv tag: tags on the ignore list never match.
func (ix *agvIndex) tagSeries(tag string) (int, bool) {
	if ix == nil || ix.ignore[normName(tag)] {
		return 0, false
	}
	return ix.lookup(tag)
}

// ---------------------------------------------------------------------------
// Pixiv tags of an account
// ---------------------------------------------------------------------------

// PixivTag is one tag a pixiv account used on its works.
type PixivTag struct {
	Tag   string   `json:"tag"`
	Count int      `json:"count"`
	Names []string `json:"names,omitempty"` // translations pixiv gives for the tag
}

// PixivTagsEntry is the cached answer for one pixiv account (cache/pixiv/tags.json).
type PixivTagsEntry struct {
	Tags        []PixivTag `json:"tags"`
	Error       string     `json:"error,omitempty"` // e.g. "not found"
	WithSession bool       `json:"with_session"`
	CheckedAt   string     `json:"checked_at"`
}

// flexString reads a JSON string, number or anything else as text ("" for the rest).
type flexString string

func (s *flexString) UnmarshalJSON(b []byte) error {
	var str string
	if json.Unmarshal(b, &str) == nil {
		*s = flexString(str)
		return nil
	}
	var n json.Number
	if json.Unmarshal(b, &n) == nil {
		*s = flexString(n.String())
	}
	return nil
}

// translationNames collects the strings of a "tag_translation" / "translation" value, which
// is a string or an object such as {"en": "Blue Archive"}.
func translationNames(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s = strings.TrimSpace(s); s != "" {
			return []string{s}
		}
		return nil
	}
	var m map[string]string
	if json.Unmarshal(raw, &m) == nil {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var out []string
		for _, k := range keys {
			if v := strings.TrimSpace(m[k]); v != "" {
				out = append(out, v)
			}
		}
		return out
	}
	return nil
}

// parsePixivTags reads the body of /ajax/user/<id>/illusts/tags: a list of
// {"tag": "...", "cnt": N, ...}. Entries without a tag are skipped.
func parsePixivTags(body json.RawMessage) ([]PixivTag, error) {
	var list []struct {
		Tag          string          `json:"tag"`
		Cnt          flexString      `json:"cnt"`
		Translation  json.RawMessage `json:"translation"`
		TagTranslate json.RawMessage `json:"tag_translation"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, err
	}
	out := make([]PixivTag, 0, len(list))
	for _, t := range list {
		tag := strings.TrimSpace(t.Tag)
		if tag == "" {
			continue
		}
		n, _ := strconv.Atoi(strings.TrimSpace(string(t.Cnt)))
		names := append(translationNames(t.Translation), translationNames(t.TagTranslate)...)
		out = append(out, PixivTag{Tag: tag, Count: max(n, 1), Names: names})
	}
	return out, nil
}

// fetchPixivTags asks pixiv for the tags of one account. A deleted account or an API error
// is cached as an entry with Error (so it is not asked again before the max age); an
// unexpected HTTP status or a network error is returned and nothing is cached.
func (a *App) fetchPixivTags(ctx context.Context, id string) (PixivTagsEntry, error) {
	if err := a.pThrottle.wait(ctx); err != nil {
		return PixivTagsEntry{}, err
	}
	headers := map[string]string{"Referer": pixivBase + "/", "Accept": "application/json"}
	if a.session != "" {
		headers["Cookie"] = "PHPSESSID=" + a.session
	}
	hitsBefore := a.rateLimitHits
	status, body, err := a.get(ctx, pixivBase+"/ajax/user/"+id+"/illusts/tags?all=1&lang=en", headers)
	if a.rateLimitHits > hitsBefore {
		a.pThrottle.d = min(a.pThrottle.d*2, 10*time.Second)
		log.Printf("pixiv delay increased to %s", a.pThrottle.d)
	}
	if err != nil {
		return PixivTagsEntry{}, err
	}
	e := PixivTagsEntry{Tags: []PixivTag{}, WithSession: a.session != "", CheckedAt: time.Now().UTC().Format(time.RFC3339)}
	var r struct {
		Error   bool            `json:"error"`
		Message string          `json:"message"`
		Body    json.RawMessage `json:"body"`
	}
	jsonErr := json.Unmarshal(body, &r)
	switch {
	case status == http.StatusNotFound:
		e.Error = "not found"
	case status != http.StatusOK:
		return PixivTagsEntry{}, fmt.Errorf("pixiv tags %s: HTTP %d (check PIXIV_PHPSESSID)", id, status)
	case jsonErr != nil:
		return PixivTagsEntry{}, fmt.Errorf("pixiv tags %s: bad JSON: %w", id, jsonErr)
	case r.Error:
		e.Error = r.Message
		if e.Error == "" {
			e.Error = "pixiv API returned an error"
		}
	default:
		tags, err := parsePixivTags(r.Body)
		if err != nil {
			e.Error = "unreadable tags"
		} else {
			e.Tags = tags
		}
	}
	a.tagCache[id] = e
	return e, nil
}

// runPixivTags reads the tags of every pixiv account of the authors list (tags read within
// maxAge come from the cache). limit > 0 caps the number of requests of this run; the
// accounts left over follow on the next run.
func (a *App) runPixivTags(ctx context.Context, maxAge time.Duration, limit int) {
	if a.tagCache == nil {
		a.tagCache = map[string]PixivTagsEntry{}
	}
	ids := a.profileAccounts()
	fetched, withTags := 0, 0
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		e, ok := a.tagCache[id]
		fresh := ok && (e.Error == "" || e.Error == "not found" || e.WithSession || a.session == "")
		if fresh && maxAge > 0 {
			if t, err := time.Parse(time.RFC3339, e.CheckedAt); err != nil || time.Since(t) > maxAge {
				fresh = false
			}
		}
		if !fresh && (limit <= 0 || fetched < limit) {
			ne, err := a.fetchPixivTags(ctx, id)
			if err != nil {
				log.Printf("warning: pixiv tags stopped at %s: %v", id, err)
				break
			}
			e = ne
			fetched++
			if fetched%25 == 0 {
				if err := a.saveAll(); err != nil {
					log.Printf("warning: saving progress: %v", err)
				}
				log.Printf("pixiv tags: %d read so far", fetched)
			}
		}
		if len(e.Tags) > 0 {
			withTags++
		}
	}
	log.Printf("pixiv tags: %d read this run; %d/%d accounts have tags", fetched, withTags, len(ids))
}

func (a *App) saveTags() error {
	if a.tagCache == nil || a.tagPath == "" {
		return nil
	}
	return saveJSONLines(a.tagPath, a.tagCache)
}

// saveJSONLines writes a map as one JSON object with one account per line, sorted by key:
//
//	{
//	"123":{"tags":[...]},
//	"456":{"tags":[...]}
//	}
//
// It is still valid JSON (loadJSON reads it as before), but much smaller than the indented
// form and a change to one account only changes one line in a diff.
func saveJSONLines(path string, m map[string]PixivTagsEntry) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var buf bytes.Buffer
	buf.WriteString("{\n")
	for i, k := range keys {
		kb, err := json.Marshal(k)
		if err != nil {
			return err
		}
		vb, err := json.Marshal(m[k])
		if err != nil {
			return err
		}
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(vb)
		if i < len(keys)-1 {
			buf.WriteByte(',')
		}
		buf.WriteByte('\n')
	}
	buf.WriteString("}\n")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ---------------------------------------------------------------------------
// Matching tags to series
// ---------------------------------------------------------------------------

// seriesHit is a series found among the tags of an account and the number of works tagged.
type seriesHit struct {
	Idx   int
	Name  string
	Count int
	Tag   string // the pixiv tag with the most works among those naming the series
}

// match returns the series the tags belong to, most works first. A tag counts once per
// series (the tag and its translation may both name it); tags used on fewer than minCount
// works are ignored.
func (ix *agvIndex) match(tags []PixivTag, minCount int) []seriesHit {
	if ix == nil {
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
			if idx, ok := ix.tagSeries(name); ok {
				hit[idx] = true
			}
		}
		for idx := range hit {
			counts[idx] += t.Count
			if b, ok := bestTag[idx]; !ok || t.Count > b.Count {
				bestTag[idx] = t
			}
		}
	}
	out := make([]seriesHit, 0, len(counts))
	for idx, n := range counts {
		out = append(out, seriesHit{Idx: idx, Name: ix.names[idx], Count: n, Tag: bestTag[idx].Tag})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// canonical turns series names into the display names AGV uses (so "崩壊：スターレイル" and
// "Honkai: Star Rail" are one series for the site's filter). Names AGV does not know are
// kept; repeated series are dropped; the order is kept.
func (ix *agvIndex) canonical(list []string) []string {
	out := make([]string, 0, len(list))
	seen := map[string]bool{}
	for _, s := range list {
		if idx, ok := ix.lookup(s); ok {
			s = ix.names[idx]
		}
		if s = strings.TrimSpace(s); s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// mergeSeries appends the series of hits to current (see canonical), skipping those
// current already has. The existing order is kept.
func (ix *agvIndex) mergeSeries(current []string, hits []seriesHit) []string {
	out := ix.canonical(current)
	seen := map[string]bool{}
	for _, s := range out {
		seen[normName(s)] = true
	}
	for _, h := range hits {
		if seen[normName(h.Name)] {
			continue
		}
		seen[normName(h.Name)] = true
		out = append(out, h.Name)
	}
	return out
}

// SeriesInfo is one entry of series.json: what the site needs to find a series by a name
// in another language or by an alias. Aliases are normalized (see normName); the site
// normalizes what the visitor types the same way.
type SeriesInfo struct {
	Name    string            `json:"name"`    // the name used in the series field of authors.json
	Names   map[string]string `json:"names"`   // the series name by language code ("ja_jp": ...); only languages it has
	Aliases []string          `json:"aliases"` // other normalized names that mean it
}

// seriesInfo lists, for every series the rows use that AGV knows, its names and aliases.
func (ix *agvIndex) seriesInfo(rows []AuthorRow) []SeriesInfo {
	used := map[string]bool{}
	for _, r := range rows {
		for _, s := range r.Series {
			used[s] = true
		}
	}
	out := []SeriesInfo{}
	for name := range used {
		idx, ok := ix.byName[name]
		if !ok {
			continue
		}
		info := SeriesInfo{Name: name, Names: map[string]string{}, Aliases: []string{}}
		known := map[string]bool{normName(name): true}
		for j, n := range ix.langNames[idx] {
			if n == "" {
				continue
			}
			info.Names[ix.langs[j]] = n
			known[normName(n)] = true
		}
		for _, k := range ix.byIdx[idx] {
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

// pixivIDOfRow returns the pixiv account id of a row's pixiv link ("" when it has none).
func pixivIDOfRow(r *AuthorRow) string {
	users, _ := pixivRefs([]string{r.Links.Pixiv})
	if len(users) == 0 {
		return ""
	}
	return users[0]
}

// applyPixivSeries gives every row's series the AGV display names and adds the series
// found in the pixiv tags of the row's account. It returns how many rows got at least one
// new series from the tags.
func (a *App) applyPixivSeries(rows []AuthorRow, minCount int) int {
	if a.agv == nil {
		return 0
	}
	changed := 0
	for i := range rows {
		before := len(rows[i].Series)
		rows[i].Series = a.agv.canonical(rows[i].Series)
		id := pixivIDOfRow(&rows[i])
		rows[i].SeriesTags = nil // derived again from the tags below
		if e, ok := a.tagCache[id]; id != "" && ok && len(e.Tags) > 0 {
			hits := a.agv.match(e.Tags, minCount)
			rows[i].Series = a.agv.mergeSeries(rows[i].Series, hits)
			for _, h := range hits {
				if h.Tag == "" {
					continue
				}
				if rows[i].SeriesTags == nil {
					rows[i].SeriesTags = map[string]string{}
				}
				rows[i].SeriesTags[h.Name] = h.Tag
			}
			if len(rows[i].Series) > before {
				changed++
			}
		}
	}
	return changed
}

// ugoiraTags are the pixiv tags (compared case-insensitively) of animated works (ugoira);
// an author with one of them makes scenes.
var ugoiraTags = []string{"うごイラ", "Ugoira"}

// applyUgoiraTags sets makesScenes on every row whose pixiv account has an ugoira tag. It
// returns how many rows were newly marked.
func (a *App) applyUgoiraTags(rows []AuthorRow) int {
	n := 0
	for i := range rows {
		id := pixivIDOfRow(&rows[i])
		if id == "" {
			continue
		}
		found := false
		for _, t := range a.tagCache[id].Tags {
			for _, u := range ugoiraTags {
				if strings.EqualFold(t.Tag, u) {
					found = true
				}
			}
		}
		if found && !rows[i].MakesScenes {
			rows[i].MakesScenes = true
			n++
		}
	}
	return n
}
