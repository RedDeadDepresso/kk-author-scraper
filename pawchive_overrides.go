package main

// Manual pawchive matches, for the authors where the automatic one is wrong. They are the
// "pawchive" field of config/overrides.json (see overrides.go), keyed by the pixiv user id of the
// author ("name" is only there for readability):
//
//	"123456": { "name": "Some Author",  "pawchive": "https://pawchive.pw/fanbox/user/123456" }
//	"987654": { "name": "Other Author", "pawchive": "patreon/987654" }
//	"555":    { "name": "Wrong Match",   "pawchive": "" }
//
// A creator (a pawchive URL, or "<service>/<id>") replaces the automatic match, an empty value
// removes it: the row then has no pawchive link, no favorited count and no pawchive icon or
// banner (its icon is the pixiv one again). An override that names a creator the pawchive list
// does not have is ignored with a warning.
//
// The overrides apply to authors.json (the rows that have that pixiv account) and to mapping.json
// (the pixiv account, the koikatsucards authors that have it and, through them, the posts and the
// lookup file), where the match then says "match": "override". They are the one way to match a
// fanbox creator whose id is not the pixiv user id.

import (
	"fmt"
	"log"
	"net/url"
	"sort"
	"strings"
)

// pawchiveOverride is one entry of the file: a creator, or none at all.
type pawchiveOverride struct {
	Service, ID string
	None        bool
}

type pawchiveOverrides map[string]pawchiveOverride

// parsePawchiveRef reads "https://pawchive.pw/fanbox/user/123" or "fanbox/123".
func parsePawchiveRef(s string) (service, id string, ok bool) {
	s = strings.TrimSpace(s)
	u, err := url.Parse(s)
	if err != nil {
		return "", "", false
	}
	segs := pathSegments(u.Path)
	switch {
	case len(segs) == 3 && segs[1] == "user":
		service, id = segs[0], segs[2]
	case len(segs) == 2:
		service, id = segs[0], segs[1]
	default:
		return "", "", false
	}
	service = strings.ToLower(service)
	return service, id, service != "" && id != ""
}

// parsePawchiveOverride reads the "pawchive" value of an override: a creator, or "" for none.
func parsePawchiveOverride(ref string) (pawchiveOverride, error) {
	if strings.TrimSpace(ref) == "" {
		return pawchiveOverride{None: true}, nil
	}
	service, id, ok := parsePawchiveRef(ref)
	if !ok {
		return pawchiveOverride{}, fmt.Errorf("%q is not a pawchive creator (use a pawchive URL or \"service/id\", or \"\" for none)", ref)
	}
	return pawchiveOverride{Service: service, ID: id}, nil
}

// overrideMatch is the pawchive match an override stands for; ok is false when the creator is
// not in the pawchive list.
func (ix *creatorIndex) overrideMatch(ov pawchiveOverride) (*PawchiveMatch, bool) {
	c := ix.byServiceID[ov.Service+"/"+ov.ID]
	if c == nil {
		return nil, false
	}
	return &PawchiveMatch{
		Service: c.Service, ID: c.ID, URL: c.url(), Name: c.Name, Favorited: c.Favorited, Match: "override",
		Candidates: []PawchiveCandidate{{Service: c.Service, ID: c.ID, URL: c.url(), Name: c.Name, Favorited: c.Favorited, Match: "override"}},
	}, true
}

// pawchiveOverrideTargets finds what the overrides apply to in the mapping: the pixiv account
// whose id is the key, and the koikatsucards authors that have that account. When two overrides
// reach the same author (it has several accounts), the lowest id wins.
func (m *Mapping) pawchiveOverrideTargets(overrides pawchiveOverrides) (bySlug map[string]pawchiveOverride, byID map[string]pawchiveOverride) {
	bySlug, byID = map[string]pawchiveOverride{}, map[string]pawchiveOverride{}
	if len(overrides) == 0 {
		return
	}
	ids := make([]string, 0, len(overrides))
	for id := range overrides {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		byID[id] = overrides[id]
	}
	for slug, au := range m.Authors {
		for _, id := range ids { // sorted: the lowest id wins
			if containsString(au.PixivUserIDs, id) {
				bySlug[slug] = overrides[id]
				break
			}
		}
	}
	return
}

// applyPawchiveOverrides replaces the pawchive match of the rows that have an override (by the
// pixiv user id of one of their accounts). icon gives the pixiv icon of a pixiv account id, for a row that loses its pawchive icon.
// Returns how many rows were changed.
func (a *App) applyPawchiveOverrides(rows []AuthorRow, icon func(userID string) string) int {
	n := 0
	for i := range rows {
		ov, ok := rowOverride(&rows[i], a.pawOverrides)
		if !ok {
			continue
		}
		r := &rows[i]
		if ov.None {
			r.Links.Pawchive, r.Favorited, r.Banner = "", 0, ""
			r.Icon = ""
			if r.Links.Pixiv != "" {
				r.Icon = icon(strings.TrimPrefix(r.Links.Pixiv, pixivBase+"/users/"))
			}
			n++
			continue
		}
		favorited := 0
		if a.pawIdx != nil {
			c := a.pawIdx.byServiceID[ov.Service+"/"+ov.ID]
			if c == nil {
				log.Printf("warning: pawchive override of %q: no creator %s/%s in the pawchive list; keeping the automatic match", r.Name, ov.Service, ov.ID)
				continue
			}
			favorited = c.Favorited
		}
		r.Links.Pawchive = pawchiveBase + "/" + ov.Service + "/user/" + ov.ID
		r.Favorited = favorited
		r.Icon = pawchiveIcon(ov.Service, ov.ID)
		r.Banner = pawchiveBanner(ov.Service, ov.ID)
		n++
	}
	return n
}
