package main

// config/overrides.json holds the manual corrections of the automatic matching. It is a JSON object
// keyed by the pixiv user id of an author (digits only, the number in pixiv.net/users/<id>); every
// value is an object with the fields to correct. A field that is missing is left to the automatic
// matching, a field that is empty removes the automatic result:
//
//	{
//	  "28009976": { "name": "ErosEnro", "telegram": ["Tag1", "Tag2"], "pawchive": "https://pawchive.pw/fanbox/user/28009976" },
//	  "85020547": { "name": "Eros",     "pawchive": "" },
//	  "12345":    { "name": "No Channel", "telegram": [] }
//	}
//
//   - "name": only for readability, so that the file says who the id is. It is never used for
//     matching and may be left out or be out of date.
//   - "pixiv", "check": likewise only for readability. -check-pawchive-icons writes them
//     (the pixiv page and how the icons compared) so that its output can be checked and pasted as is.
//   - "telegram": a hashtag, or a list of hashtags (with or without the "#"), replacing the
//     automatic ones; "" or [] gives the author none (telegram.go).
//   - "pawchive": a pawchive creator, as a URL or "<service>/<id>", replacing the automatic
//     match; "" removes it (pawchive_overrides.go).
//
// An override applies to the authors that have that pixiv account: the row of authors.json whose
// pixiv account (or one of its accounts) is the id, the koikatsucards authors of that account and
// the account itself. Authors with the same name but another pixiv account are not touched.
//
// A missing file is not an error. An unknown field, a key that is not a pixiv user id or an
// invalid value is, so that a typo does not silently do nothing.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
)

var pixivIDRe = regexp.MustCompile(`^\d+$`)

// authorOverride is the value of one author in overrides.json. A pointer tells "not given"
// from "given and empty".
type authorOverride struct {
	Name     string   `json:"name,omitempty"` // for readability only; never used
	Pixiv    string   `json:"pixiv,omitempty"` // for readability only: the pixiv page, to check a pawchive match by hand (-check-pawchive-icons)
	Check    string   `json:"check,omitempty"` // for readability only: how the match was verified (-check-pawchive-icons)
	Telegram *TagList `json:"telegram,omitempty"`
	Pawchive *string  `json:"pawchive,omitempty"`
}

// overrides are the manual corrections, by pixiv user id.
type overrides struct {
	Telegram map[string][]string // pixiv user id -> hashtags without "#"; an empty list means none
	Pawchive pawchiveOverrides
}

func loadOverrides(path string) (*overrides, error) {
	out := &overrides{Telegram: map[string][]string{}, Pawchive: pawchiveOverrides{}}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return out, nil
	}
	raw := map[string]authorOverride{}
	seen := map[string]bool{}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for key, ov := range raw {
		id := strings.TrimSpace(key)
		if !pixivIDRe.MatchString(id) {
			return nil, fmt.Errorf("%s: %q: the key must be a pixiv user id (digits only); use the \"name\" field for the author's name", path, key)
		}
		if _, dup := seen[id]; dup {
			return nil, fmt.Errorf("%s: pixiv user id %s is listed twice", path, id)
		}
		seen[id] = true
		if ov.Telegram != nil {
			list := []string{}
			for _, tag := range *ov.Telegram {
				if c := cleanHashtag(tag); c != "" {
					list = append(list, c)
				}
			}
			out.Telegram[id] = list
		}
		if ov.Pawchive != nil {
			p, err := parsePawchiveOverride(*ov.Pawchive)
			if err != nil {
				return nil, fmt.Errorf("%s: %q: %w", path, key, err)
			}
			out.Pawchive[id] = p
		}
	}
	return out, nil
}

// count returns how many corrections there are.
func (o *overrides) count() int {
	return len(o.Telegram) + len(o.Pawchive)
}

