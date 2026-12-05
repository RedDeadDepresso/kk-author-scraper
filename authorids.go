package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"sort"
	"strings"
)

// Author ids
//
// Every row of authors.json has an id that stays the same from run to run. The rows are
// rebuilt each run (their order, names and links change), so the id is not kept in the row
// alone: author_ids.json remembers, for every id, the anchors the author was last seen
// with. An anchor is an identifier that does not change when the author is renamed:
//
//	pixiv:<account id>   kc:<koikatsucards slug>   bepis:<bepis name>   name:<name>
//
// (the name anchor is only used by rows that have none of the others). A row takes the id of
// the registry entry that shares an anchor with it, the strongest anchor first, and then
// the registry learns the row's current anchors. A row that matches nothing gets the next
// number. Ids are never reused, even when their author disappears.

// idEntry is one id and the anchors its author has been seen with.
type idEntry struct {
	ID      int      `json:"id"`
	Anchors []string `json:"anchors"`
}

// idRegistry is the content of author_ids.json.
type idRegistry struct {
	Next    int          `json:"next"`             // the id of the next new author
	Authors []*idEntry   `json:"authors"`          // every id ever given, even of authors that are gone
	Merged  map[int]int  `json:"merged,omitempty"` // id of an author that became part of another -> that id
}

func anchorName(n string) string {
	if k := normName(n); k != "" {
		return k
	}
	return "=" + strings.TrimSpace(n) // names without letters or digits (".", ":)")
}

// anchors lists the anchors of a row, strongest first.
func (r AuthorRow) anchors() []string {
	var out []string
	for _, id := range pixivAccountIDs([]string{r.Links.Pixiv}) {
		out = append(out, "pixiv:"+id)
	}
	if u, err := url.Parse(r.Links.Koikatsucards); err == nil {
		if s := u.Query().Get("author"); s != "" {
			out = append(out, "kc:"+s)
		}
	}
	if u, err := url.Parse(r.Links.Bepis); err == nil {
		if n := u.Query().Get("cardAuthor"); n != "" {
			out = append(out, "bepis:"+anchorName(n))
		}
	}
	if len(out) == 0 {
		out = append(out, "name:"+anchorName(r.Name))
	}
	return out
}

// loadIDRegistry reads author_ids.json. When the file does not exist yet, the registry starts
// from the ids that the rows of the previous authors.json (seed) already have, if any.
func loadIDRegistry(path string, seed *authorIndex) (*idRegistry, error) {
	g := &idRegistry{Next: 1}
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(b, g); err != nil {
			// never start over: that would hand out ids that are already taken
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	case errors.Is(err, os.ErrNotExist):
		if seed != nil {
			have := map[int]bool{}
			for _, e := range seed.entries {
				if e.prev == nil || e.prev.ID <= 0 || have[e.prev.ID] {
					continue
				}
				have[e.prev.ID] = true
				g.Authors = append(g.Authors, &idEntry{ID: e.prev.ID, Anchors: e.prev.anchors()})
			}
		}
	default:
		return nil, err
	}
	for _, e := range g.Authors {
		if e.ID >= g.Next {
			g.Next = e.ID + 1
		}
	}
	for old := range g.Merged {
		if old >= g.Next {
			g.Next = old + 1
		}
	}
	return g, nil
}

// assign sets the ID of every row and updates the registry.
func (g *idRegistry) assign(rows []AuthorRow) {
	byID := map[int]*idEntry{}
	byAnchor := map[string]int{}
	for _, e := range g.Authors {
		byID[e.ID] = e
		for _, a := range e.Anchors {
			byAnchor[a] = e.ID
		}
	}

	type merge struct {
		into   int
		others []int
	}
	var merges []merge
	claimed := map[int]bool{}
	rowAnchors := make([][]string, len(rows))
	for i := range rows {
		anchors := rows[i].anchors()
		rowAnchors[i] = anchors
		var cands []int // ids that share an anchor with the row, strongest anchor first
		for _, a := range anchors {
			if id, ok := byAnchor[a]; ok && !containsInt(cands, id) {
				cands = append(cands, id)
			}
		}
		chosen := 0
		for _, id := range cands {
			if !claimed[id] {
				chosen = id
				break
			}
		}
		if chosen == 0 {
			chosen = g.Next
			g.Next++
			e := &idEntry{ID: chosen}
			g.Authors = append(g.Authors, e)
			byID[chosen] = e
		}
		claimed[chosen] = true
		rows[i].ID = chosen
		var others []int
		for _, id := range cands {
			if id != chosen {
				others = append(others, id)
			}
		}
		merges = append(merges, merge{chosen, others})
	}

	// an id of the row's candidates that no row took is an author that became part of this
	// one (an id that another row took is an author that was split in two: it stays)
	for _, m := range merges {
		for _, old := range m.others {
			if claimed[old] || byID[old] == nil {
				continue
			}
			e := byID[m.into]
			for _, a := range byID[old].Anchors {
				e.Anchors = append(e.Anchors, a)
				byAnchor[a] = m.into
			}
			delete(byID, old)
			g.Authors = removeEntry(g.Authors, old)
			if g.Merged == nil {
				g.Merged = map[int]int{}
			}
			for k, v := range g.Merged {
				if v == old {
					g.Merged[k] = m.into
				}
			}
			g.Merged[old] = m.into
		}
	}

	// the registry learns the current anchors of every row
	for i := range rows {
		e := byID[rows[i].ID]
		for _, a := range rowAnchors[i] {
			if old, ok := byAnchor[a]; ok && old != e.ID && byID[old] != nil {
				byID[old].Anchors = removeString(byID[old].Anchors, a)
			}
			byAnchor[a] = e.ID
			e.Anchors = addUnique(e.Anchors, a)
		}
	}
	sort.Slice(g.Authors, func(i, j int) bool { return g.Authors[i].ID < g.Authors[j].ID })
	for _, e := range g.Authors {
		e.Anchors = uniqueSorted(e.Anchors)
	}
}

func uniqueSorted(list []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, s := range list {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func containsInt(list []int, v int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func removeEntry(list []*idEntry, id int) []*idEntry {
	var out []*idEntry
	for _, e := range list {
		if e.ID != id {
			out = append(out, e)
		}
	}
	return out
}

// assignAuthorIDs gives every row its id from the registry at path and saves the registry.
func (a *App) assignAuthorIDs(rows []AuthorRow, path string) error {
	g, err := loadIDRegistry(path, a.fileIdx)
	if err != nil {
		return err
	}
	before := g.Next
	g.assign(rows)
	log.Printf("author ids: %d rows, %d new ids, %d ids in %s", len(rows), g.Next-before, len(g.Authors), path)
	return saveJSONIndent(path, g)
}
