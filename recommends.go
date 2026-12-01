package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"time"
)

// ---------------------------------------------------------------------------
// pixiv "similar authors": /ajax/user/<id>/recommends
//
// For every pixiv account of an author, pixiv lists up to 20 similar accounts. Those that
// are not in the authors list yet are remembered here; extraAccounts then hands them to the
// same path as the kknow.cc / Telegram accounts (profile read, then addKknowAuthors), so
// they end up as rows of authors.json. Accounts that are already known (mapping or
// authors.json) are skipped.
// ---------------------------------------------------------------------------

// RecommendEntry caches the answer for one seed account.
type RecommendEntry struct {
	IDs         []string `json:"ids"` // recommended pixiv account ids, in pixiv's order
	Error       string   `json:"error,omitempty"`
	WithSession bool     `json:"with_session"`
	CheckedAt   string   `json:"checked_at"`
}

// RecommendFound is an account that was found through a recommendation and was not known
// before. It stays here after it joined authors.json, so it is not used as a seed itself
// (unless -pixiv-recommends-snowball is set).
type RecommendFound struct {
	Name    string `json:"name,omitempty"`
	From    string `json:"from"` // the seed account whose recommendations listed it
	FoundAt string `json:"found_at"`
}

// RecommendCache is cache/pixiv/recommends.json.
type RecommendCache struct {
	Users map[string]RecommendEntry `json:"users"` // seed account -> its recommendations
	Found map[string]RecommendFound `json:"found"` // newly discovered accounts
}

func (c *RecommendCache) init() {
	if c.Users == nil {
		c.Users = map[string]RecommendEntry{}
	}
	if c.Found == nil {
		c.Found = map[string]RecommendFound{}
	}
}

// recUser is one recommended account of a pixiv response.
type recUser struct {
	ID   string
	Name string
}

// parseRecommends reads the body of /ajax/user/<id>/recommends. The account ids come from
// body.recommendUsers (in pixiv's order); the names from body.users.
func parseRecommends(body []byte) ([]recUser, error) {
	var r struct {
		Error   bool   `json:"error"`
		Message string `json:"message"`
		Body    struct {
			RecommendUsers []struct {
				UserID string `json:"userId"`
			} `json:"recommendUsers"`
			Users []struct {
				UserID string `json:"userId"`
				Name   string `json:"name"`
			} `json:"users"`
		} `json:"body"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, err
	}
	if r.Error {
		msg := r.Message
		if msg == "" {
			msg = "pixiv API returned an error"
		}
		return nil, fmt.Errorf("%s", msg)
	}
	names := map[string]string{}
	for _, u := range r.Body.Users {
		names[u.UserID] = u.Name
	}
	var out []recUser
	seen := map[string]bool{}
	for _, u := range r.Body.RecommendUsers {
		if !isDigits(u.UserID) || seen[u.UserID] {
			continue
		}
		seen[u.UserID] = true
		out = append(out, recUser{ID: u.UserID, Name: names[u.UserID]})
	}
	return out, nil
}

// fetchRecommends asks pixiv for the accounts similar to id. The names are returned too
// (they are not cached per seed, only for the accounts that turn out to be new).
func (a *App) fetchRecommends(ctx context.Context, id string) (RecommendEntry, []recUser, error) {
	if err := a.pThrottle.wait(ctx); err != nil {
		return RecommendEntry{}, nil, err
	}
	headers := map[string]string{"Referer": pixivBase + "/", "Accept": "application/json"}
	if a.session != "" {
		headers["Cookie"] = "PHPSESSID=" + a.session
	}
	hitsBefore := a.rateLimitHits
	u := fmt.Sprintf("%s/ajax/user/%s/recommends?userNum=20&workNum=3&isR18=true&lang=en", pixivBase, id)
	status, body, err := a.get(ctx, u, headers)
	if a.rateLimitHits > hitsBefore {
		a.pThrottle.d = min(a.pThrottle.d*2, 10*time.Second)
		log.Printf("pixiv delay increased to %s", a.pThrottle.d)
	}
	if err != nil {
		return RecommendEntry{}, nil, err
	}
	e := RecommendEntry{IDs: []string{}, WithSession: a.session != "", CheckedAt: time.Now().UTC().Format(time.RFC3339)}
	switch {
	case status == http.StatusNotFound:
		e.Error = "not found"
		return e, nil, nil
	case status != http.StatusOK:
		return RecommendEntry{}, nil, fmt.Errorf("pixiv recommends %s: HTTP %d (check PIXIV_PHPSESSID)", id, status)
	}
	users, perr := parseRecommends(body)
	if perr != nil {
		// an error message of pixiv itself (e.g. deleted account) is final; broken JSON is not
		var probe struct {
			Error bool `json:"error"`
		}
		if json.Unmarshal(body, &probe) == nil && probe.Error {
			e.Error = perr.Error()
			return e, nil, nil
		}
		return RecommendEntry{}, nil, fmt.Errorf("pixiv recommends %s: bad JSON: %w", id, perr)
	}
	for _, ru := range users {
		e.IDs = append(e.IDs, ru.ID)
	}
	return e, users, nil
}

// recommendSeeds lists the pixiv accounts whose recommendations are read: the accounts of the
// mapping and of the authors file. Accounts that were themselves found through a
// recommendation are left out unless snowball is set, so the list does not grow by a full
// generation every run.
func (a *App) recommendSeeds(snowball bool) []string {
	var ids []string
	for id := range a.corePixivAccounts() {
		if !snowball {
			if _, found := a.recs.Found[id]; found {
				continue
			}
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// recommendFoundAccounts lists the accounts found through recommendations.
func (a *App) recommendFoundAccounts() []string {
	if a.recs == nil {
		return nil
	}
	ids := make([]string, 0, len(a.recs.Found))
	for id := range a.recs.Found {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// runRecommends reads the recommendations of every seed account (answers younger than maxAge
// come from the cache; limit > 0 caps the requests of this run) and remembers the accounts
// that are not known yet. Known = in the mapping, in authors.json, or found before.
// Returns how many new accounts were found.
func (a *App) runRecommends(ctx context.Context, maxAge time.Duration, limit int, snowball bool) int {
	if a.recs == nil {
		a.recs = &RecommendCache{}
	}
	a.recs.init()
	known := a.corePixivAccounts()         // the seeds are known by definition
	for _, id := range a.extraAccounts() { // kknow.cc / Telegram accounts and those found before
		known[id] = true
	}
	seeds := a.recommendSeeds(snowball)
	fetched, found := 0, 0
	for _, seed := range seeds {
		if ctx.Err() != nil {
			break
		}
		e, ok := a.recs.Users[seed]
		fresh := ok && (e.Error == "" || e.WithSession || a.session == "")
		if fresh && maxAge > 0 {
			if t, err := time.Parse(time.RFC3339, e.CheckedAt); err != nil || time.Since(t) > maxAge {
				fresh = false
			}
		}
		var users []recUser
		if !fresh {
			if limit > 0 && fetched >= limit {
				continue
			}
			ne, nu, err := a.fetchRecommends(ctx, seed)
			if err != nil {
				log.Printf("warning: pixiv recommendations stopped at %s: %v", seed, err)
				break
			}
			e, users = ne, nu
			a.recs.Users[seed] = e
			fetched++
			if fetched%25 == 0 {
				if err := a.saveAll(); err != nil {
					log.Printf("warning: saving progress: %v", err)
				}
				log.Printf("pixiv recommendations: %d read so far, %d new accounts", fetched, found)
			}
		}
		// A cached answer has no names; the profile read supplies them for new accounts.
		names := map[string]string{}
		for _, u := range users {
			names[u.ID] = u.Name
		}
		for _, id := range e.IDs {
			if known[id] {
				continue
			}
			if _, dup := a.recs.Found[id]; dup {
				continue
			}
			a.recs.Found[id] = RecommendFound{Name: names[id], From: seed, FoundAt: time.Now().UTC().Format(time.RFC3339)}
			found++
		}
		for _, id := range e.IDs { // also covers accounts found earlier in this run
			known[id] = true
		}
	}
	log.Printf("pixiv recommendations: %d seed accounts, %d requests this run, %d new accounts (%d found in total)",
		len(seeds), fetched, found, len(a.recs.Found))
	return found
}

// saveRecommends writes cache/pixiv/recommends.json (nothing when the step never ran).
func (a *App) saveRecommends() error {
	if a.recs == nil || a.recsPath == "" {
		return nil
	}
	a.recs.init()
	return saveJSON(a.recsPath, a.recs)
}
