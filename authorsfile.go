package main

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
)

// fileAuthor is one entry of authors.json, reduced to what the scraper uses to match
// authors: the name, its aliases and the account links derived from the row.
type fileAuthor struct {
	Name  string
	Aliases []string
	Links []string
	prev  *AuthorRow // the row as stored in the file
	// synthetic marks an entry made up from a kknow.cc pixiv profile (not a line of the file).
	// A real entry always wins over a synthetic one with the same name or alias, so that a
	// stranger's pixiv profile called "Eros" cannot take over the entry of "ErosEnro".
	synthetic bool
}

// pick keeps the entries of a match list that are synthetic (or real).
func pick(list []*fileAuthor, synthetic bool) []*fileAuthor {
	var out []*fileAuthor
	for _, e := range list {
		if e.synthetic == synthetic {
			out = append(out, e)
		}
	}
	return out
}

// accountLinks turns a stored row into the pixiv / fanbox / patreon links the matching code
// understands. The pawchive url of a row is mapped back to the creator it points to.
func (r *AuthorRow) accountLinks() []string {
	var links []string
	if r.Links.Pixiv != "" {
		links = append(links, r.Links.Pixiv)
	}
	if u, err := url.Parse(r.Links.Pawchive); err == nil && u.Host != "" {
		if segs := pathSegments(u.Path); len(segs) == 3 && segs[1] == "user" && isDigits(segs[2]) {
			switch segs[0] {
			case "fanbox":
				links = append(links, "https://www.fanbox.cc/creator/"+segs[2])
			case "patreon":
				links = append(links, "https://www.patreon.com/user?u="+segs[2])
			}
		}
	}
	return links
}

// pixivIDs returns the pixiv account ids found in the links of the entry.
func (e *fileAuthor) pixivIDs() []string {
	users := pixivAccountIDs(e.Links)
	return users
}

// sameAccount reports whether two entries can be the same author as far as their pixiv
// accounts tell: true when either has no pixiv account (nothing says they differ) or when
// they share one. Two entries with the same name but different pixiv accounts are different
// authors.
func sameAccount(a, b *fileAuthor) bool {
	ia, ib := a.pixivIDs(), b.pixivIDs()
	if len(ia) == 0 || len(ib) == 0 {
		return true
	}
	for _, x := range ia {
		for _, y := range ib {
			if x == y {
				return true
			}
		}
	}
	return false
}

// sameAuthor keeps, out of entries that matched one name, only those that can be the same
// author: the entries of other pixiv accounts are dropped, so they keep their own row
// instead of being merged into another author's. The account that stays is the one with a pixiv
// id from ids, else the one whose entry name is exactly one of names, else the first with
// a pixiv account. Entries without a pixiv account are never told apart.
func sameAuthor(entries []*fileAuthor, ids []string, names ...string) []*fileAuthor {
	if len(entries) < 2 {
		return entries
	}
	var lead *fileAuthor
	choose := func(ok func(e *fileAuthor) bool) {
		for _, e := range entries {
			if lead == nil && len(e.pixivIDs()) > 0 && ok(e) {
				lead = e
			}
		}
	}
	choose(func(e *fileAuthor) bool {
		for _, id := range e.pixivIDs() {
			for _, want := range ids {
				if id == want {
					return true
				}
			}
		}
		return false
	})
	choose(func(e *fileAuthor) bool {
		for _, n := range names {
			if strings.TrimSpace(e.Name) == strings.TrimSpace(n) {
				return true
			}
		}
		return false
	})
	choose(func(e *fileAuthor) bool { return true })
	if lead == nil { // none of them has a pixiv account
		return entries
	}
	var out []*fileAuthor
	for _, e := range entries {
		if e == lead || sameAccount(e, lead) {
			out = append(out, e)
		}
	}
	return out
}

// authorIndex looks up authors.json entries by normalized name or alias.
type authorIndex struct {
	byName  map[string][]*fileAuthor
	byAlias map[string][]*fileAuthor
	byExact map[string][]*fileAuthor // names without letters or digits ("." or ":)"), by exact name
	entries []*fileAuthor            // every entry in file order
	count   int

	byPixiv  map[string][]*fileAuthor // entries by the pixiv account ids in their links (built on demand)
	byPixivN int                      // len(entries) when byPixiv was built
}

func newAuthorIndex() *authorIndex {
	return &authorIndex{
		byName:  map[string][]*fileAuthor{},
		byAlias: map[string][]*fileAuthor{},
		byExact: map[string][]*fileAuthor{},
	}
}

// add puts an entry in the index: by normalized name, and by normalized alias.
func (ix *authorIndex) add(e *fileAuthor) {
	ix.entries = append(ix.entries, e)
	nameKey := normName(e.Name)
	if nameKey != "" {
		ix.byName[nameKey] = append(ix.byName[nameKey], e)
	} else if n := strings.TrimSpace(e.Name); n != "" {
		ix.byExact[n] = append(ix.byExact[n], e)
	}
	seen := map[string]bool{nameKey: true}
	for _, al := range e.Aliases {
		k := normName(al)
		if k == "" {
			// an alias without letters or digits (":)") can only be found by its exact text
			if t := strings.TrimSpace(al); t != "" && t != strings.TrimSpace(e.Name) {
				ix.byExact[t] = append(ix.byExact[t], e)
			}
			continue
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		ix.byAlias[k] = append(ix.byAlias[k], e)
	}
}

func loadAuthorsFile(path string) (*authorIndex, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rows []AuthorRow
	if err := json.Unmarshal(b, &rows); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errors.New("no authors in file")
	}
	ix := newAuthorIndex()
	ix.count = len(rows)
	for i := range rows {
		r := &rows[i]
		ix.add(&fileAuthor{Name: r.Name, Aliases: r.Aliases, Links: r.accountLinks(), prev: r})
	}
	return ix, nil
}

// find returns the entry for a koikatsucards author name. A primary-name match
// beats an alias match. If the best tier has several entries the result is
// ambiguous and entry is nil, so callers fall back to the pixiv API.
func (ix *authorIndex) find(name string) (entry *fileAuthor, ambiguous bool) {
	return ix.findMatching(name, nil)
}

// findMatching is find over the entries that ok accepts (nil accepts all): an entry that ok
// rejects does not count toward a tier's matches, so it cannot make a match ambiguous.
func (ix *authorIndex) findMatching(name string, ok func(*fileAuthor) bool) (entry *fileAuthor, ambiguous bool) {
	key := normName(name)
	// real entries (both tiers) are tried before the synthetic ones made from kknow profiles
	for _, synthetic := range []bool{false, true} {
		var tiers []map[string][]*fileAuthor
		if key == "" {
			tiers = []map[string][]*fileAuthor{{"": ix.byExact[strings.TrimSpace(name)]}}
		} else {
			tiers = []map[string][]*fileAuthor{ix.byName, ix.byAlias}
		}
		for _, tier := range tiers {
			var matches []*fileAuthor
			for _, e := range pick(tier[key], synthetic) {
				if ok == nil || ok(e) {
					matches = append(matches, e)
				}
			}
			switch len(matches) {
			case 0:
				continue
			case 1:
				return matches[0], false
			default:
				return nil, true
			}
		}
	}
	return nil, false
}

// findForAccount returns the entries of a koikatsucards author whose pixiv account is id:
//  1. the entries that list that account, whatever their name (real entries win over
//     synthetic ones; the one whose name matches comes first);
//  2. else the one entry that matches the name and lists no pixiv account at all (an entry
//     of another account is another author with the same name);
//  3. when the account is not known (id == ""), the entry that find gives.
func (ix *authorIndex) findForAccount(name, id string) []*fileAuthor {
	if id != "" {
		if len(ix.byPixiv) == 0 || ix.byPixivN != len(ix.entries) {
			ix.byPixiv = map[string][]*fileAuthor{}
			for _, e := range ix.entries {
				for _, pid := range e.pixivIDs() {
					ix.byPixiv[pid] = append(ix.byPixiv[pid], e)
				}
			}
			ix.byPixivN = len(ix.entries)
		}
		var real, synth []*fileAuthor
		for _, e := range ix.byPixiv[id] {
			if e.synthetic {
				synth = append(synth, e)
			} else {
				real = append(real, e)
			}
		}
		found := real
		if len(found) == 0 {
			found = synth
		}
		if len(found) > 0 {
			key := normName(name)
			sort.SliceStable(found, func(i, j int) bool {
				ni, nj := normName(found[i].Name) == key, normName(found[j].Name) == key
				return ni && !nj
			})
			return found
		}
		e, _ := ix.findMatching(name, func(e *fileAuthor) bool { return len(e.pixivIDs()) == 0 })
		if e != nil {
			return []*fileAuthor{e}
		}
		return nil
	}
	if e, _ := ix.find(name); e != nil {
		return []*fileAuthor{e}
	}
	return nil
}

// findAll is like find but returns every entry of the best matching tier, so callers
// can tell which entries a name touches even when the match is ambiguous. Entries of the
// same name but a different pixiv account are other authors: only the entries of one account
// are returned (see sameAuthor).
func (ix *authorIndex) findAll(name string) []*fileAuthor {
	return ix.findAllFor(name, nil)
}

// findAllFor is findAll for a caller that already knows pixiv accounts of the author: when
// the name touches entries of several accounts, the entries of one of those accounts win.
func (ix *authorIndex) findAllFor(name string, ids []string) []*fileAuthor {
	key := normName(name)
	for _, synthetic := range []bool{false, true} {
		var tiers []map[string][]*fileAuthor
		if key == "" {
			tiers = []map[string][]*fileAuthor{{"": ix.byExact[strings.TrimSpace(name)]}}
		} else {
			tiers = []map[string][]*fileAuthor{ix.byName, ix.byAlias}
		}
		for _, tier := range tiers {
			if matches := pick(tier[key], synthetic); len(matches) > 0 {
				return sameAuthor(matches, ids, name)
			}
		}
	}
	return nil
}

var pixivUserRe = regexp.MustCompile(`pixiv\.net/(?:[a-z]{2}/)?users/(\d+)|pixiv\.net/member\.php\?id=(\d+)`)

// pixivAccountIDs extracts the pixiv account ids from a list of links.
func pixivAccountIDs(links []string) (users []string) {
	for _, l := range links {
		if m := pixivUserRe.FindStringSubmatch(l); m != nil {
			id := m[1]
			if id == "" {
				id = m[2]
			}
			users = addUnique(users, id)
		}
	}
	return users
}

// Handle identifies a pawchive creator referenced by a fanbox / patreon link.
type Handle struct {
	Service string // "fanbox" or "patreon"
	IsID    bool   // true: Value is the numeric creator id; false: Value is the public_id (lowercase)
	Value   string
}

var patreonReserved = map[string]bool{}

func init() {
	for _, w := range []string{"home", "login", "signup", "posts", "about", "bepatron", "checkout", "collections",
		"explore", "apps", "policy", "user", "cw", "c", "join", "m", "pledges", "settings", "search"} {
		patreonReserved[w] = true
	}
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func pathSegments(p string) []string {
	var out []string
	for _, seg := range strings.Split(p, "/") {
		if seg != "" {
			out = append(out, seg)
		}
	}
	return out
}

// creatorHandles extracts fanbox and patreon creator references from links:
//
//	https://NAME.fanbox.cc/, https://fanbox.cc/@NAME      -> fanbox public_id
//	https://www.fanbox.cc/creator/123                      -> fanbox id
//	patreon.com/NAME, /cw/NAME, /c/NAME, /join/NAME        -> patreon public_id
//	patreon.com/u123, patreon.com/user?u=123               -> patreon id
func creatorHandles(links []string) []Handle {
	var out []Handle
	for _, l := range links {
		l = strings.TrimSpace(l)
		if !strings.Contains(l, "://") {
			l = "https://" + l
		}
		u, err := url.Parse(l)
		if err != nil || u.Host == "" {
			continue
		}
		host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
		segs := pathSegments(u.Path)

		switch {
		case host == "fanbox.cc":
			if len(segs) > 0 && strings.HasPrefix(segs[0], "@") && len(segs[0]) > 1 {
				out = append(out, Handle{"fanbox", false, strings.ToLower(segs[0][1:])})
			} else if len(segs) > 1 && segs[0] == "creator" && isDigits(segs[1]) {
				out = append(out, Handle{"fanbox", true, segs[1]})
			}
		case strings.HasSuffix(host, ".fanbox.cc"):
			if sub := strings.TrimSuffix(host, ".fanbox.cc"); sub != "" && !strings.Contains(sub, ".") {
				out = append(out, Handle{"fanbox", false, sub})
			}
		case host == "patreon.com":
			name := ""
			if len(segs) > 0 {
				switch strings.ToLower(segs[0]) {
				case "user":
					if v := u.Query().Get("u"); isDigits(v) {
						out = append(out, Handle{"patreon", true, v})
					}
					continue
				case "cw", "c", "join", "m":
					if len(segs) > 1 {
						name = segs[1]
					}
				default:
					name = segs[0]
				}
			}
			name = strings.ToLower(name)
			if name == "" || patreonReserved[name] {
				continue
			}
			if len(name) > 1 && name[0] == 'u' && isDigits(name[1:]) {
				out = append(out, Handle{"patreon", true, name[1:]})
			} else {
				out = append(out, Handle{"patreon", false, name})
			}
		}
	}
	return out
}

// containsString reports whether list holds s.
func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}