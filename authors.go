package main

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	sceneArchiveURL = "https://rentry.co/SceneArchive"
	namesURL        = "https://raw.githubusercontent.com/RedDeadDepresso/pepper-scene-hasher/refs/heads/main/config/names.json"
)

// ---------------------------------------------------------------------------
// Output (data/authors.json, which is also the scraper's author list)
// ---------------------------------------------------------------------------

type AuthorLinks struct {
	Pixiv         string `json:"pixiv"`
	Download      DownloadLinks `json:"download"`
	Pawchive      string `json:"pawchive"`
	Bepis         string `json:"bepis"` // the bepis author page with the most cards
	Koikatsucards string `json:"koikatsucards"`
}

// DownloadLinks are the places an author's files can be downloaded from.
type DownloadLinks struct {
	Mega        string `json:"mega"`        // first mega.nz link on the author's pixiv profiles
	Drive       string `json:"drive"`       // first google drive link on the author's pixiv profiles
	Buzzheavier string `json:"buzzheavier"` // scene archive link on buzzheavier
	Fileditch   string `json:"fileditch"`   // scene archive link on fileditch
}

// setScene stores a Scene Archive link under its host.
func (d *DownloadLinks) setScene(raw string) {
	if u, err := url.Parse(raw); err == nil && strings.HasPrefix(strings.ToLower(u.Hostname()), "fileditch") {
		d.Fileditch = raw
		return
	}
	d.Buzzheavier = raw
}

// count returns how many of the links are not empty.
func (l AuthorLinks) count() int {
	n := 0
	for _, v := range []string{l.Pixiv, l.Download.Mega, l.Download.Drive, l.Download.Buzzheavier, l.Download.Fileditch, l.Pawchive, l.Bepis, l.Koikatsucards} {
		if v != "" {
			n++
		}
	}
	return n
}

// linkCount counts the row's links plus one for its Telegram tags (used as a sort tie-breaker).
func (r AuthorRow) linkCount() int {
	n := r.Links.count()
	if len(r.Telegram) > 0 {
		n++
	}
	return n
}

// AuthorRow is one entry of authors.json. Missing values are "" / false / [].
type AuthorRow struct {
	ID       int      `json:"id"` // stays the same from run to run (authorids.go)
	Name     string   `json:"name"`
	Telegram TagList  `json:"telegram"` // channel hashtags, each including the "#"; [] when none
	Aliases    []string `json:"aliases"`
	Series   []string `json:"series"`
	// SeriesTags maps a series (as named in Series) to the pixiv tag the author's works
	// carry for it, which can differ from the series name (e.g. "ブルアカ" for "Blue Archive").
	// The site opens <pixiv url>/illustrations/<tag>. Only series found in the pixiv tags
	// are listed; omitted when there are none.
	SeriesTags map[string]string `json:"seriesTags,omitempty"`
	// Characters are the characters found in the author's pixiv tags (characters.go), named
	// as in characters.json; CharacterTags maps each to the pixiv tag the works carry for it.
	// Both are omitted when there are none.
	Characters    []string          `json:"characters,omitempty"`
	CharacterTags map[string]string `json:"characterTags,omitempty"`
	IsRecommended  bool              `json:"isRecommended"`
	InSceneArchive bool              `json:"inSceneArchive"` // on the Scene Archive page or in names.json
	MakesScenes    bool              `json:"makesScenes"`
	Favorited      int               `json:"favorited"`
	Icon           string            `json:"icon"`
	Banner         string            `json:"banner"`
	Links          AuthorLinks       `json:"links"`

	// pixivIDs are all the pixiv accounts of the author, for the manual overrides (which are
	// keyed by pixiv user id); Links.Pixiv is only the primary one. Not written to the file.
	pixivIDs []string
}

// accountIDs lists the pixiv user ids of the row: the primary account first, then the others.
func (r *AuthorRow) accountIDs() []string {
	ids := pixivAccountIDs([]string{r.Links.Pixiv})
	for _, id := range r.pixivIDs {
		ids = addUnique(ids, id)
	}
	return ids
}

// rowOverride returns the entry of an overrides map (keyed by pixiv user id) that belongs to the
// row: the one of its first account that has one.
func rowOverride[T any](r *AuthorRow, overrides map[string]T) (T, bool) {
	for _, id := range r.accountIDs() {
		if v, ok := overrides[id]; ok {
			return v, true
		}
	}
	var zero T
	return zero, false
}

// ---------------------------------------------------------------------------
// Cached downloads
// ---------------------------------------------------------------------------

// fetchCached returns the body of rawURL, cached on disk. A fresh cache means no
// request; a failed request falls back to a stale cache when there is one.
func (a *App) fetchCached(ctx context.Context, label, rawURL, cachePath string, maxAge time.Duration, validate func([]byte) error) ([]byte, error) {
	st, statErr := os.Stat(cachePath)
	if statErr == nil && time.Since(st.ModTime()) < maxAge {
		if b, err := os.ReadFile(cachePath); err == nil && validate(b) == nil {
			return b, nil
		}
	}
	status, body, err := a.get(ctx, rawURL, nil)
	if err == nil && status != http.StatusOK {
		err = fmt.Errorf("%s: HTTP %d", label, status)
	}
	if err == nil {
		err = validate(body) // reject challenge/error pages before caching them
	}
	if err == nil {
		if os.MkdirAll(filepath.Dir(cachePath), 0o755) == nil {
			tmp := cachePath + ".tmp"
			if os.WriteFile(tmp, body, 0o644) == nil {
				os.Rename(tmp, cachePath)
			}
		}
		return body, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if statErr == nil {
		if b, rerr := os.ReadFile(cachePath); rerr == nil && validate(b) == nil {
			log.Printf("warning: %v; using stale %s cache", err, label)
			return b, nil
		}
	}
	return nil, err
}

// ---------------------------------------------------------------------------
// Scene Archive (rentry): download links and the crown (recommended) marker
// ---------------------------------------------------------------------------

// DownloadLink is one link of the Scene Archive page.
type DownloadLink struct {
	Text  string
	URL   string
	Crown bool // preceded by a crown emoji = recommended
}

var (
	anchorRe = regexp.MustCompile(`(?s)<a\s[^>]*?href="([^"]+)"[^>]*>(.*?)</a>`)
	tagRe    = regexp.MustCompile(`<[^>]+>`)
	// the crown sits right before the link's wrapping <span>
	crownRe = regexp.MustCompile("\U0001F451\\s*(?:<span[^>]*>)?\\s*$")
)

func isDownloadHost(h string) bool {
	h = strings.ToLower(h)
	return strings.Contains(h, "buzzheavier") || strings.HasPrefix(h, "fileditch")
}

// parseSceneArchive extracts file-host links from the rendered rentry page.
// Struck-through (<del>) entries are removed archives and are skipped.
func parseSceneArchive(page string) []DownloadLink {
	var out []DownloadLink
	for _, loc := range anchorRe.FindAllStringSubmatchIndex(page, -1) {
		href := html.UnescapeString(page[loc[2]:loc[3]])
		u, err := url.Parse(href)
		if err != nil || !isDownloadHost(u.Hostname()) {
			continue
		}
		inner := page[loc[4]:loc[5]]
		if strings.Contains(inner, "<del") {
			continue
		}
		text := strings.TrimSpace(html.UnescapeString(tagRe.ReplaceAllString(inner, "")))
		if text == "" {
			continue
		}
		from := loc[0] - 300
		if from < 0 {
			from = 0
		}
		out = append(out, DownloadLink{Text: text, URL: href, Crown: crownRe.MatchString(page[from:loc[0]])})
	}
	return out
}

// ---------------------------------------------------------------------------
// names.json (pepper-scene-hasher): which authors make scenes + rentry name -> author name
// ---------------------------------------------------------------------------

var nameSuffixRe = regexp.MustCompile(`_\d{4}(?:-\d{2}-\d{2})?$`)

// parseNames reads names.json. Keys are archive folder names ("AnnaAnon_2026") and
// values are the authors.json name (or null). It returns the set of normalized
// values (authors that make scenes) and normalized key-without-year -> value.
func parseNames(b []byte) (makesScenes map[string]bool, keyToAuthor map[string]string, err error) {
	var raw map[string]*string
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, nil, err
	}
	makesScenes = map[string]bool{}
	keyToAuthor = map[string]string{}
	for k, v := range raw {
		if v == nil || strings.TrimSpace(*v) == "" {
			continue
		}
		makesScenes[normName(*v)] = true
		keyToAuthor[normName(nameSuffixRe.ReplaceAllString(k, ""))] = *v
	}
	return makesScenes, keyToAuthor, nil
}

// authorSources holds what the rentry page and names.json tell us.
type authorSources struct {
	makesScenes map[string]bool         // normalized authors.json names that make scenes
	byAuthor    map[string]DownloadLink // normalized authors.json name -> link (via names.json)
	byText      map[string]DownloadLink // normalized rentry link text -> link
}

func newSources() *authorSources {
	return &authorSources{
		makesScenes: map[string]bool{},
		byAuthor:    map[string]DownloadLink{},
		byText:      map[string]DownloadLink{},
	}
}

func buildSources(links []DownloadLink, makesScenes map[string]bool, keyToAuthor map[string]string) *authorSources {
	s := newSources()
	for k := range makesScenes {
		s.makesScenes[k] = true
	}
	for _, l := range links {
		k := normName(l.Text)
		if k == "" {
			continue
		}
		if _, dup := s.byText[k]; !dup {
			s.byText[k] = l
		}
		if author, ok := keyToAuthor[k]; ok {
			ak := normName(author)
			if _, dup := s.byAuthor[ak]; !dup {
				s.byAuthor[ak] = l
			}
		}
	}
	return s
}

// find looks up the candidate names (most reliable first). The authors.json name
// route through names.json wins over a plain text match.
func (s *authorSources) find(names ...string) (makesScenes bool, dl DownloadLink, ok bool) {
	for _, n := range names {
		k := normName(n)
		if k == "" {
			continue
		}
		if s.makesScenes[k] {
			makesScenes = true
		}
		if d, f := s.byAuthor[k]; f && !ok {
			dl, ok = d, true
		}
	}
	if !ok {
		for _, n := range names {
			if k := normName(n); k != "" {
				if d, f := s.byText[k]; f {
					return makesScenes, d, true
				}
			}
		}
	}
	return makesScenes, dl, ok
}

type sourceOpts struct {
	NamesURL, NamesFile   string
	RentryURL, RentryFile string
	CacheDir              string
	MaxAge                time.Duration
}

// loadAuthorSources never fails the run: missing sources just leave
// download / isRecommended / makesScenes empty, with a warning.
func (a *App) loadAuthorSources(ctx context.Context, o sourceOpts) *authorSources {
	var links []DownloadLink
	var makesScenes map[string]bool
	var keyToAuthor map[string]string

	validateNames := func(b []byte) error { _, _, err := parseNames(b); return err }
	validateRentry := func(b []byte) error {
		if !strings.Contains(string(b), "buzzheavier") {
			return fmt.Errorf("page has no download links")
		}
		return nil
	}

	var nb []byte
	var err error
	if o.NamesFile != "" {
		nb, err = os.ReadFile(o.NamesFile)
	} else {
		nb, err = a.fetchCached(ctx, "names.json", o.NamesURL, filepath.Join(o.CacheDir, "names.json"), o.MaxAge, validateNames)
	}
	if err == nil {
		makesScenes, keyToAuthor, err = parseNames(nb)
	}
	if err != nil {
		log.Printf("warning: names.json unavailable (%v): makesScenes will be false and downloads unmatched", err)
	}

	var rb []byte
	if o.RentryFile != "" {
		rb, err = os.ReadFile(o.RentryFile)
	} else {
		rb, err = a.fetchCached(ctx, "Scene Archive page", o.RentryURL, filepath.Join(o.CacheDir, "scene_archive.html"), o.MaxAge, validateRentry)
	}
	if err != nil {
		log.Printf("warning: Scene Archive page unavailable (%v): download and isRecommended will be empty", err)
	} else {
		links = parseSceneArchive(string(rb))
	}

	src := buildSources(links, makesScenes, keyToAuthor)
	log.Printf("author sources: %d archive links, %d linked via names.json, %d makesScenes names", len(links), len(src.byAuthor), len(src.makesScenes))
	return src
}

// ---------------------------------------------------------------------------
// Pixiv profile icons (only for authors without a pawchive account)
// ---------------------------------------------------------------------------

// ProfileEntry caches a pixiv /ajax/user lookup.
type ProfileEntry struct {
	Available   bool   `json:"available"`
	Name        string `json:"name,omitempty"`
	Image       string `json:"image,omitempty"`
	Error       string `json:"error,omitempty"`
	WithSession bool   `json:"with_session"`
	CheckedAt   string `json:"checked_at"`
	// Profile is set once the description, homepage and social links were read (entries
	// from before that only have the name and the icon).
	Profile bool          `json:"profile,omitempty"`
	Comment string        `json:"comment,omitempty"` // the description as plain text
	Webpage string        `json:"webpage,omitempty"`
	Links   []ProfileLink `json:"links,omitempty"`
}

func (a *App) pixivProfile(ctx context.Context, id string) (ProfileEntry, error) {
	if a.profileCache == nil {
		a.profileCache = map[string]ProfileEntry{}
	}
	if e, ok := a.profileCache[id]; ok && (e.Available || e.WithSession || a.session == "") {
		return e, nil
	}
	return a.fetchPixivProfile(ctx, id)
}

// fetchPixivProfile always asks pixiv and stores the answer in the profile cache.
func (a *App) fetchPixivProfile(ctx context.Context, id string) (ProfileEntry, error) {
	if a.profileCache == nil {
		a.profileCache = map[string]ProfileEntry{}
	}
	if err := a.pThrottle.wait(ctx); err != nil {
		return ProfileEntry{}, err
	}
	headers := map[string]string{"Referer": pixivBase + "/", "Accept": "application/json"}
	if a.session != "" {
		headers["Cookie"] = "PHPSESSID=" + a.session
	}
	hitsBefore := a.rateLimitHits
	status, body, err := a.get(ctx, pixivBase+"/ajax/user/"+id+"?full=1", headers)
	if a.rateLimitHits > hitsBefore {
		a.pThrottle.d = min(a.pThrottle.d*2, 10*time.Second)
		log.Printf("pixiv delay increased to %s", a.pThrottle.d)
	}
	if err != nil {
		return ProfileEntry{}, err
	}
	e := ProfileEntry{WithSession: a.session != "", CheckedAt: time.Now().UTC().Format(time.RFC3339)}
	var r struct {
		Error   bool            `json:"error"`
		Message string          `json:"message"`
		Body    json.RawMessage `json:"body"`
	}
	jsonErr := json.Unmarshal(body, &r)
	switch {
	case status == http.StatusNotFound:
		e.Error, e.Profile = "not found", true
	case status != http.StatusOK:
		return ProfileEntry{}, fmt.Errorf("pixiv user %s: HTTP %d (check PIXIV_PHPSESSID)", id, status)
	case jsonErr != nil:
		return ProfileEntry{}, fmt.Errorf("pixiv user %s: bad JSON: %w", id, jsonErr)
	case r.Error:
		e.Profile = true // nothing to read, and no reason to ask again before maxAge
		e.Error = r.Message
		if e.Error == "" {
			e.Error = "pixiv API returned an error"
		}
	default:
		e = profileFromBody(r.Body, e)
	}
	a.profileCache[id] = e
	return e, nil
}

// ---------------------------------------------------------------------------
// isSeries reports whether a post's work name is a real series; placeholders such as
// "Original" or "Unknown" are not listed in the series field.
func isSeries(work string) bool {
	switch strings.ToLower(strings.TrimSpace(work)) {
	case "", "original", "unknown", "unknown work":
		return false
	}
	return true
}

// Building the authors list
// ---------------------------------------------------------------------------

func pawchiveIcon(service, id string) string { return pawchiveBase + "/icons/" + service + "/" + id }
func pawchiveBanner(service, id string) string {
	return pawchiveBase + "/banners/" + service + "/" + id
}

// aliasSet collects display aliases, skipping the name itself and case-insensitive duplicates.
type aliasSet struct {
	seen map[string]bool
	list []string
}

func newAliasSet(name string) *aliasSet {
	s := &aliasSet{seen: map[string]bool{}, list: []string{}}
	s.seen[strings.ToLower(strings.TrimSpace(name))] = true
	return s
}

func (s *aliasSet) add(v string) {
	v = strings.TrimSpace(v)
	// only case-insensitive exact duplicates are dropped: "Anna Anon" and "anna-anon" are
	// useful aliases of "AnnaAnon" for searching
	k := strings.ToLower(v)
	if v == "" || s.seen[k] {
		return
	}
	s.seen[k] = true
	s.list = append(s.list, v)
}

// primaryPixiv returns the pixiv account of an author: the owner of its posts (see
// setAccount), "" when it is not known yet.
func (m *Mapping) primaryPixiv(au *Author) string {
	if len(au.PixivUserIDs) == 0 {
		return ""
	}
	if pu := m.PixivUsers[au.PixivUserIDs[0]]; pu != nil {
		return pu.URL
	}
	return pixivBase + "/users/" + au.PixivUserIDs[0]
}

// bepisByCards orders bepis names by card count (desc), then name.
func (m *Mapping) bepisByCards(names []string) []string {
	out := append([]string(nil), names...)
	count := func(n string) int {
		if ba := m.BepisAuthors[n]; ba != nil {
			return ba.CardCount
		}
		return 0
	}
	sort.Slice(out, func(i, j int) bool {
		if count(out[i]) != count(out[j]) {
			return count(out[i]) > count(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

// topBepisURL returns the bepis author page of the name with the most cards ("" for none).
func (m *Mapping) topBepisURL(names []string) string {
	if sorted := m.bepisByCards(names); len(sorted) > 0 {
		return m.bepisURL(sorted[0])
	}
	return ""
}

func (m *Mapping) bepisURL(name string) string {
	if ba := m.BepisAuthors[name]; ba != nil && ba.URL != "" {
		return ba.URL
	}
	return bepisAuthorURL(name)
}

// buildAuthorRows creates one row per koikatsucards author, one per bepis author that
// is not linked to a koikatsucards author (case variants are merged), and one per
// authors.json entry that matched neither.
func (a *App) buildAuthorRows(ctx context.Context, src *authorSources, lookupIcons bool) []AuthorRow {
	m := a.mapping
	if src == nil {
		src = newSources()
	}

	// series per author (work names of their posts, most frequent first)
	seriesCount := map[string]map[string]int{}
	for _, p := range m.Posts {
		w := strings.TrimSpace(p.WorkName)
		if p.AuthorSlug == "" || !isSeries(w) {
			continue
		}
		if seriesCount[p.AuthorSlug] == nil {
			seriesCount[p.AuthorSlug] = map[string]int{}
		}
		seriesCount[p.AuthorSlug][w]++
	}

	iconsDisabled := false
	icon := func(userID string) string {
		if e, ok := a.profileCache[userID]; ok && e.Available {
			return e.Image
		}
		if !lookupIcons || iconsDisabled {
			return ""
		}
		e, err := a.pixivProfile(ctx, userID)
		if err != nil {
			log.Printf("warning: pixiv icon lookup failed (%v); skipping further icon lookups", err)
			iconsDisabled = true
			return ""
		}
		if e.Available {
			return e.Image
		}
		return ""
	}

	var rows []AuthorRow

	// authors.json entries that already have a row (matched by name/alias or by pixiv account)
	usedEntries := map[*fileAuthor]bool{}
	knownPixiv := map[string]bool{}
	markUsed := func(name string, ids ...string) {
		if a.fileIdx != nil {
			for _, e := range a.fileIdx.findAllFor(name, ids) {
				usedEntries[e] = true
			}
		}
	}

	slugs := make([]string, 0, len(m.Authors))
	for slug := range m.Authors {
		slugs = append(slugs, slug)
	}
	sort.Strings(slugs)

	kcRows := map[string]int{} // koikatsucards tag name -> index of its row
	for _, slug := range slugs {
		au := m.Authors[slug]
		if len(au.PixivUserIDs) == 0 {
			markUsed(au.Name) // account unknown: every entry of the name is taken, so none gets a row of its own
		}
		for _, id := range au.PixivUserIDs {
			knownPixiv[id] = true
		}
		// the authors.json entries of this author: those that list its pixiv account, else the
		// one entry of its name that lists no account (see findForAccount)
		var entries []*fileAuthor
		var entry *fileAuthor
		if a.fileIdx != nil {
			accountID := ""
			if len(au.PixivUserIDs) > 0 {
				accountID = au.PixivUserIDs[0]
			}
			entries = a.fileIdx.findForAccount(au.Name, accountID)
			for _, e := range entries {
				usedEntries[e] = true
			}
			if len(entries) > 0 {
				entry = entries[0]
			}
		}
		// the row is named after the pixiv account (its name on pixiv), the entry of
		// authors.json overrides it, and the koikatsucards tag name is kept as an alias
		name := au.Name
		lookupNames := []string{au.Name}
		if len(au.PixivUserIDs) > 0 {
			if pu := m.PixivUsers[au.PixivUserIDs[0]]; pu != nil && strings.TrimSpace(pu.Name) != "" {
				name = strings.TrimSpace(pu.Name)
				lookupNames = []string{name, au.Name}
			}
		}
		if entry != nil && entry.Name != "" {
			name = entry.Name
			lookupNames = []string{entry.Name, au.Name}
			if len(au.PixivUserIDs) > 0 {
				if pu := m.PixivUsers[au.PixivUserIDs[0]]; pu != nil && strings.TrimSpace(pu.Name) != "" {
					lookupNames = append(lookupNames, strings.TrimSpace(pu.Name))
				}
			}
		}

		aliases := newAliasSet(name)
		if len(au.PixivUserIDs) > 0 {
			if pu := m.PixivUsers[au.PixivUserIDs[0]]; pu != nil {
				aliases.add(pu.Name)
			}
		}
		for _, e := range entries {
			aliases.add(e.Name)
			for _, al := range e.Aliases {
				aliases.add(al)
			}
		}
		aliases.add(au.Name)
		bepisNames := make([]string, 0, len(au.Bepis))
		for _, b := range au.Bepis {
			bepisNames = append(bepisNames, b.Name)
			aliases.add(b.Name)
		}

		row := AuthorRow{
			Name:   name,
			Aliases:  aliases.list,
			Series: []string{},
			Links:  AuthorLinks{Koikatsucards: authorURL(slug)},
		}
		row.Links.Bepis = m.topBepisURL(bepisNames)
		row.Links.Pixiv = m.primaryPixiv(au)
		profileIDs := append([]string(nil), au.PixivUserIDs...)
		for _, e := range entries {
			for _, id := range pixivAccountIDs(e.Links) {
				profileIDs = addUnique(profileIDs, id)
			}
		}
		row.pixivIDs = profileIDs
		row.Links.Download.Mega, row.Links.Download.Drive = m.profileFileLinks(profileIDs)

		makesScenes, dl, ok := src.find(lookupNames...)
		row.MakesScenes = makesScenes
		row.InSceneArchive = ok || makesScenes
		if ok {
			row.Links.Download.setScene(dl.URL)
			row.IsRecommended = dl.Crown
		}

		if au.Pawchive != nil {
			row.Links.Pawchive = au.Pawchive.URL
			row.Favorited = au.Pawchive.Favorited
			row.Icon = pawchiveIcon(au.Pawchive.Service, au.Pawchive.ID)
			row.Banner = pawchiveBanner(au.Pawchive.Service, au.Pawchive.ID)
		} else if row.Links.Pixiv != "" {
			row.Icon = icon(strings.TrimPrefix(row.Links.Pixiv, pixivBase+"/users/"))
		}

		counts := seriesCount[slug]
		for w := range counts {
			row.Series = append(row.Series, w)
		}
		sort.Slice(row.Series, func(i, j int) bool {
			if counts[row.Series[i]] != counts[row.Series[j]] {
				return counts[row.Series[i]] > counts[row.Series[j]]
			}
			return row.Series[i] < row.Series[j]
		})
		kcRows[au.Name] = len(rows)
		rows = append(rows, row)
	}

	// bepis authors with no koikatsucards author; names differing only by case/punctuation are merged
	groups := map[string][]string{}
	nameKey := map[string]string{} // bepis name -> its key in groups
	for name, ba := range m.BepisAuthors {
		if len(ba.KoikatsuAuthorURLs) > 0 {
			continue
		}
		k := normName(name)
		if k == "" {
			// names without letters or digits ("." or ":)") cannot be matched by
			// normalized name; an identical name on a koikatsucards row is the same author
			if i, ok := kcRows[name]; ok {
				if rows[i].Links.Bepis == "" {
					rows[i].Links.Bepis = m.bepisURL(name)
				}
				markUsed(name)
				continue
			}
			k = name
		} else if a.fileIdx != nil {
			// a bepis name that is an alias of an authors.json entry belongs to that
			// entry's author, so it joins the group of the entry's own name
			if e, _ := a.fileIdx.find(name); e != nil {
				if ek := normName(e.Name); ek != "" {
					k = ek
				}
			}
		}
		groups[k] = append(groups[k], name)
		nameKey[name] = k
	}

	// bepis names that always appear together on the same cards are one author:
	// merge their groups, whatever their spelling
	parent := map[string]string{}
	var root func(string) string
	root = func(x string) string {
		if p, ok := parent[x]; ok && p != x {
			r := root(p)
			parent[x] = r
			return r
		}
		return x
	}
	for name, k := range nameKey {
		for _, mem := range m.BepisAuthors[name].Group {
			mk, ok := nameKey[mem]
			if !ok {
				continue
			}
			ra, rb := root(k), root(mk)
			if ra < rb {
				parent[rb] = ra
			} else if rb < ra {
				parent[ra] = rb
			}
		}
	}
	merged := map[string][]string{}
	for k, names := range groups {
		r := root(k)
		merged[r] = append(merged[r], names...)
	}
	groups = merged

	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		names := m.bepisByCards(groups[k])
		// the authors.json entries of the group; entries of another pixiv account are other
		// authors with the same name: they are not merged into this row and keep their own
		var entries []*fileAuthor
		if a.fileIdx != nil {
			for _, n := range names {
				for _, e := range a.fileIdx.findAll(n) {
					dup := false
					for _, x := range entries {
						dup = dup || x == e
					}
					if !dup {
						entries = append(entries, e)
					}
				}
			}
			entries = sameAuthor(entries, nil, names...)
			for _, e := range entries {
				usedEntries[e] = true
			}
		}
		// a single matching authors.json entry that only knows the bepis name as an alias
		// (the author was renamed) decides the name; a bepis name that matches the entry's own
		// name keeps its bepis spelling. The bepis names become aliases.
		rowName := names[0]
		if a.fileIdx != nil {
			if len(entries) == 1 && strings.TrimSpace(entries[0].Name) != "" {
				sameName := false
				for _, n := range names {
					sameName = sameName || normName(n) == normName(entries[0].Name)
				}
				if !sameName {
					rowName = strings.TrimSpace(entries[0].Name)
				}
			}
		}
		row := AuthorRow{
			Name:   rowName,
			Aliases:  []string{},
			Series: []string{},
			Links:  AuthorLinks{Bepis: m.bepisURL(names[0])},
		}
		aliases := newAliasSet(rowName)
		for _, n := range names {
			aliases.add(n)
		}
		if a.fileIdx != nil { // keep what the file already has for this author: names, aliases, pixiv account
			var ids, entryLinks []string
			for _, e := range entries {
				aliases.add(e.Name)
				for _, al := range e.Aliases {
					aliases.add(al)
				}
				u := pixivAccountIDs(e.Links)
				ids = append(ids, u...)
				entryLinks = append(entryLinks, e.Links...)
			}
			if len(ids) > 0 {
				row.pixivIDs = ids
				row.Links.Pixiv = pixivBase + "/users/" + ids[0]
				row.Links.Download.Mega, row.Links.Download.Drive = m.profileFileLinks(ids)
				row.Icon = icon(ids[0])
				// the pixiv account also finds the pawchive creator (fanbox id, or a fanbox /
				// patreon link on the profile), as for the rows made of an authors.json entry
				if a.pawIdx != nil {
					paw := a.pawIdx.resolve(ids, append([]string{rowName}, names...),
						creatorHandles(append(append([]string{}, entryLinks...), m.profileLinkURLs(ids)...)))
					if paw != nil {
						if paw.Service == "fanbox" {
							for _, id := range ids {
								if id == paw.ID {
									row.Links.Pixiv = pixivBase + "/users/" + id
								}
							}
						}
						row.Links.Pawchive = paw.URL
						row.Favorited = paw.Favorited
						row.Icon = pawchiveIcon(paw.Service, paw.ID)
						row.Banner = pawchiveBanner(paw.Service, paw.ID)
					}
				}
			}
		}
		row.Aliases = aliases.list
		makesScenes, dl, ok := src.find(names...)
		row.MakesScenes = makesScenes
		row.InSceneArchive = ok || makesScenes
		if ok {
			row.Links.Download.setScene(dl.URL)
			row.IsRecommended = dl.Crown
		}
		rows = append(rows, row)
	}

	// authors.json entries matched by neither koikatsucards nor bepis
	if a.fileIdx != nil {
		for _, e := range a.fileIdx.entries {
			if usedEntries[e] || strings.TrimSpace(e.Name) == "" {
				continue
			}
			ids := pixivAccountIDs(e.Links)
			shared := false
			for _, id := range ids {
				if knownPixiv[id] {
					shared = true
				}
			}
			if shared {
				continue
			}
			row := AuthorRow{Name: e.Name, Aliases: []string{}, Series: []string{}, pixivIDs: ids}
			aliases := newAliasSet(e.Name)
			for _, al := range e.Aliases {
				aliases.add(al)
			}
			row.Aliases = aliases.list
			row.Links.Download.Mega, row.Links.Download.Drive = a.mapping.profileFileLinks(ids)

			var paw *PawchiveMatch
			if a.pawIdx != nil {
				paw = a.pawIdx.resolve(ids, []string{e.Name}, creatorHandles(append(append([]string{}, e.Links...), a.mapping.profileLinkURLs(ids)...)))
			}
			pawID := ""
			if paw != nil && paw.Service == "fanbox" {
				pawID = paw.ID
			}
			primary := ""
			for _, id := range ids {
				if primary == "" || id == pawID {
					primary = id
				}
			}
			if primary != "" {
				if pu := m.PixivUsers[primary]; pu != nil {
					row.Links.Pixiv = pu.URL
				} else {
					row.Links.Pixiv = pixivBase + "/users/" + primary
				}
			}
			if paw != nil {
				row.Links.Pawchive = paw.URL
				row.Favorited = paw.Favorited
				row.Icon = pawchiveIcon(paw.Service, paw.ID)
				row.Banner = pawchiveBanner(paw.Service, paw.ID)
			} else if a.pawIdx == nil && e.prev != nil && e.prev.Links.Pawchive != "" {
				// no pawchive list this run (-no-pawchive): keep what the file has
				row.Links.Pawchive, row.Favorited = e.prev.Links.Pawchive, e.prev.Favorited
				row.Icon, row.Banner = e.prev.Icon, e.prev.Banner
			} else if primary != "" {
				row.Icon = icon(primary)
			}
			lookup := append([]string{e.Name}, e.Aliases...)
			makesScenes, dl, ok := src.find(lookup...)
			row.MakesScenes = makesScenes
			row.InSceneArchive = ok || makesScenes
			if ok {
				row.Links.Download.setScene(dl.URL)
			row.IsRecommended = dl.Crown
			}
			rows = append(rows, row)
		}
	}

	if n := a.applyPawchiveOverrides(rows, icon); n > 0 {
		log.Printf("pawchive: %d rows set by a manual override", n)
	}

	if n := a.telegram.apply(rows); a.telegram != nil {
		log.Printf("telegram: %d authors linked to a hashtag", n)
	}

	if n := a.applyUgoiraTags(rows); n > 0 {
		log.Printf("pixiv tags: %d authors marked makesScenes by an ugoira tag", n)
	}
	if n := a.applyPixivSeries(rows, max(1, a.tagMinCount)); a.agv != nil {
		log.Printf("pixiv tags: %d authors got series from their pixiv tags", n)
	}
	if n := a.applyPixivCharacters(rows, max(1, a.charMinCount), a.charMax); a.agv != nil && a.charsOn {
		log.Printf("pixiv tags: %d authors got characters from their pixiv tags", n)
	}

	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Favorited != rows[j].Favorited {
			return rows[i].Favorited > rows[j].Favorited
		}
		if li, lj := rows[i].linkCount(), rows[j].linkCount(); li != lj {
			return li > lj
		}
		return strings.ToLower(rows[i].Name) < strings.ToLower(rows[j].Name)
	})
	return rows
}