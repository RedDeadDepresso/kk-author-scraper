package main

// -check-pawchive-icons: verifies the pawchive creators that were matched by NAME only.
// Every pixiv account (of the mapping and of authors.json) is matched again by name and by the
// links on its profile; see iconCheckTargets for why the saved matches are not used.
//
// A name match is a guess. This command downloads the pawchive icon of every such creator and the
// icon of the pixiv account it was matched to, and compares the two pictures. Creators whose
// icons look the same are almost certainly the right person, and are written to a JSON file in
// the format of config/overrides.json, so the entries can be pasted into it (which turns the
// guess into a confirmed "override"):
//
//	{
//	  "123456": {
//	    "name": "Some Author",
//	    "pixiv": "https://www.pixiv.net/users/123456",
//	    "pawchive": "https://pawchive.pw/patreon/user/987654",
//	    "check": "icons match: hash distance 3/64, color difference 12/441"
//	  }
//	}
//
// "pixiv" and "check" are only there so that you can look at both pages before pasting; they are
// accepted by overrides.json and never used. The icons that do NOT match (or that could not be
// compared) go to a second file, <out>.unmatched.json, which is only a report: it is not in the
// overrides format, because a mismatch is not a correction by itself.
//
// The pictures are compared with a difference hash (dHash) of a 9x8 grayscale thumbnail, plus the
// average colour, which is robust against rescaling and JPEG/WebP re-compression.
// Nothing of the mapping is written; only the pixiv profile cache gains the profiles that had to
// be fetched.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"log"
	"math"
	"math/bits"
	"net/http"
	"sort"
	"strings"
	"time"

	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/webp"
)

const (
	iconHashW = 9 // 9 columns give 8 comparisons per row
	iconHashH = 8 // 8 rows -> 64 bits

	// iconColorTolerance is the largest distance between the average RGB colours (0..441) of two
	// icons that are still considered the same picture.
	iconColorTolerance = 48.0
)

type iconCheckOptions struct {
	OutPath   string
	Threshold int           // largest dHash hamming distance (0..64) that counts as the same icon
	Delay     time.Duration // pause between image downloads (per host)
	Max       int           // compare at most this many creators (0 = all)
}

// iconSig is what is kept of an icon to compare it with another.
type iconSig struct {
	hash uint64
	rgb  [3]float64 // average colour
}

// iconSigOf computes the signature of an image.
func iconSigOf(img image.Image) iconSig {
	px := boxResize(img, iconHashW, iconHashH)
	gray := make([]float64, len(px))
	var sig iconSig
	for i, p := range px {
		gray[i] = 0.299*p[0] + 0.587*p[1] + 0.114*p[2]
		for c := 0; c < 3; c++ {
			sig.rgb[c] += p[c] / float64(len(px))
		}
	}
	bit := uint(0)
	for y := 0; y < iconHashH; y++ {
		for x := 0; x < iconHashW-1; x++ {
			if gray[y*iconHashW+x] > gray[y*iconHashW+x+1] {
				sig.hash |= 1 << bit
			}
			bit++
		}
	}
	return sig
}

// boxResize shrinks img to w*h cells, each the average colour (0..255) of the pixels it covers.
// Transparent pixels count as white.
func boxResize(img image.Image, w, h int) [][3]float64 {
	b := img.Bounds()
	bw, bh := b.Dx(), b.Dy()
	out := make([][3]float64, w*h)
	if bw == 0 || bh == 0 {
		return out
	}
	for dy := 0; dy < h; dy++ {
		y0 := b.Min.Y + dy*bh/h
		y1 := b.Min.Y + (dy+1)*bh/h
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for dx := 0; dx < w; dx++ {
			x0 := b.Min.X + dx*bw/w
			x1 := b.Min.X + (dx+1)*bw/w
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var sum [3]float64
			n := 0
			for y := y0; y < y1 && y < b.Max.Y; y++ {
				for x := x0; x < x1 && x < b.Max.X; x++ {
					r, g, bl, a := img.At(x, y).RGBA() // premultiplied, 16 bit
					white := 0xffff - a
					sum[0] += float64(r+white) / 257
					sum[1] += float64(g+white) / 257
					sum[2] += float64(bl+white) / 257
					n++
				}
			}
			if n > 0 {
				for c := 0; c < 3; c++ {
					out[dy*w+dx][c] = sum[c] / float64(n)
				}
			}
		}
	}
	return out
}

// compareIcons returns the hamming distance of the hashes (0..64) and the distance of the average
// colours (0..441).
func compareIcons(a, b iconSig) (dist int, color float64) {
	dist = bits.OnesCount64(a.hash ^ b.hash)
	var sq float64
	for c := 0; c < 3; c++ {
		d := a.rgb[c] - b.rgb[c]
		sq += d * d
	}
	return dist, math.Sqrt(sq)
}

// ---------------------------------------------------------------------------
// Output
// ---------------------------------------------------------------------------

// iconCheckMatch is one entry of the overrides-format file.
type iconCheckMatch struct {
	Name     string `json:"name"`
	Pixiv    string `json:"pixiv"`
	Pawchive string `json:"pawchive"`
	Check    string `json:"check"`
}

// iconCheckMiss is one entry of the report of icons that did not match.
type iconCheckMiss struct {
	Name              string `json:"name"`
	Pixiv             string `json:"pixiv"`
	PawchiveCandidate string `json:"pawchive_candidate"`
	Check             string `json:"check"`
}

type iconTarget struct {
	pixivID string
	name    string
	paw     *PawchiveMatch
}

// iconCheckTargets lists the pixiv accounts whose pawchive creator is matched by name only.
//
// The matches saved in mapping.json and authors.json cannot be used for this: authors.json
// turns the pawchive link of a row into a fanbox/patreon link of that row (accountLinks), which
// the next run reads as a "link" match, so a name match becomes a "link" match after one run.
// The accounts are therefore matched again here, with the evidence that exists independently of
// earlier runs: the names (pixiv profile, koikatsucards author, authors.json row and aliases)
// and the links on the pixiv profile. Accounts that still end up with a name match are the
// ones to verify. Accounts with a manual pawchive override are left out.
func (a *App) iconCheckTargets() []iconTarget {
	m := a.mapping
	profileName := func(id string) string {
		if e, ok := a.profileCache[id]; ok && e.Available {
			return e.Name
		}
		return ""
	}
	targets := map[string]iconTarget{}
	check := func(primary, display string, ids, names []string) {
		for _, id := range ids {
			if _, ok := a.pawOverrides[id]; ok {
				return
			}
			names = append(names, profileName(id))
		}
		paw := a.pawIdx.resolve(ids, names, creatorHandles(m.profileLinkURLs(ids)))
		if paw == nil || paw.Match != "name" {
			return
		}
		if display == "" {
			display = profileName(primary)
		}
		targets[primary] = iconTarget{pixivID: primary, name: display, paw: paw}
	}

	for id, pu := range m.PixivUsers {
		names := []string{pu.Name}
		display := pu.Name
		for _, slug := range pu.AuthorSlugs {
			if au := m.Authors[slug]; au != nil {
				names = append(names, au.Name)
				if display == "" {
					display = au.Name
				}
			}
		}
		check(id, display, []string{id}, names)
	}
	if a.fileIdx != nil {
		for _, e := range a.fileIdx.entries {
			ids := pixivAccountIDs(e.Links)
			if len(ids) == 0 || strings.TrimSpace(e.Name) == "" {
				continue
			}
			inMapping := false
			for _, id := range ids {
				if m.PixivUsers[id] != nil {
					inMapping = true // already checked through the mapping
				}
			}
			if inMapping {
				continue
			}
			if _, dup := targets[ids[0]]; dup {
				continue
			}
			check(ids[0], strings.TrimSpace(e.Name), ids, append([]string{e.Name}, e.Aliases...))
		}
	}
	list := make([]iconTarget, 0, len(targets))
	for _, t := range targets {
		list = append(list, t)
	}
	sort.Slice(list, func(i, j int) bool {
		if len(list[i].pixivID) != len(list[j].pixivID) {
			return len(list[i].pixivID) < len(list[j].pixivID)
		}
		return list[i].pixivID < list[j].pixivID
	})
	return list
}

// downloadIcon fetches and decodes one image.
func (a *App) downloadIcon(ctx context.Context, th *throttle, url string, headers map[string]string) (image.Image, error) {
	if err := th.wait(ctx); err != nil {
		return nil, err
	}
	if headers == nil {
		headers = map[string]string{}
	}
	headers["Accept"] = "image/*"
	status, body, err := a.get(ctx, url, headers)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", status)
	}
	img, _, err := image.Decode(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("not a readable image: %w", err)
	}
	return img, nil
}

// runIconCheck compares the icons of every name-matched pawchive creator and writes the result.
// The caller has loaded the mapping, the profile cache, the overrides and the authors file.
func (a *App) runIconCheck(ctx context.Context, creators []Creator, opts iconCheckOptions) error {
	if len(creators) == 0 {
		return errors.New("pawchive creators list is empty")
	}
	a.pawIdx = buildIndex(creators)

	targets := a.iconCheckTargets()
	log.Printf("icon check: %d creators matched by name only", len(targets))
	if opts.Max > 0 && len(targets) > opts.Max {
		targets = targets[:opts.Max]
	}

	pawThrottle := throttle{d: opts.Delay}
	imgThrottle := throttle{d: opts.Delay}
	pixivHeaders := func() map[string]string { return map[string]string{"Referer": pixivBase + "/"} }

	matches := map[string]iconCheckMatch{}
	misses := map[string]iconCheckMiss{}
	var runErr error

	for i, t := range targets {
		if ctx.Err() != nil {
			runErr = ctx.Err()
			break
		}
		pixivURL := pixivBase + "/users/" + t.pixivID
		miss := func(reason string) {
			misses[t.pixivID] = iconCheckMiss{Name: t.name, Pixiv: pixivURL, PawchiveCandidate: t.paw.URL, Check: reason}
		}

		pawImg, err := a.downloadIcon(ctx, &pawThrottle, pawchiveIcon(t.paw.Service, t.paw.ID), nil)
		if err != nil {
			if ctx.Err() != nil {
				runErr = ctx.Err()
				break
			}
			miss("could not compare: pawchive icon: " + err.Error())
			continue
		}
		prof, err := a.pixivProfile(ctx, t.pixivID)
		if err != nil {
			runErr = err // usually a blocked or expired PIXIV_PHPSESSID: stop, keep what we have
			break
		}
		if !prof.Available || prof.Image == "" {
			reason := prof.Error
			if reason == "" {
				reason = "no profile image"
			}
			miss("could not compare: pixiv profile: " + reason)
			continue
		}
		pixImg, err := a.downloadIcon(ctx, &imgThrottle, prof.Image, pixivHeaders())
		if err != nil {
			if ctx.Err() != nil {
				runErr = ctx.Err()
				break
			}
			miss("could not compare: pixiv icon: " + err.Error())
			continue
		}

		dist, color := compareIcons(iconSigOf(pawImg), iconSigOf(pixImg))
		detail := fmt.Sprintf("hash distance %d/64, color difference %.0f/441", dist, color)
		if dist <= opts.Threshold && color <= iconColorTolerance {
			matches[t.pixivID] = iconCheckMatch{Name: t.name, Pixiv: pixivURL, Pawchive: t.paw.URL, Check: "icons match: " + detail}
		} else {
			miss("icons differ: " + detail)
		}
		if (i+1)%25 == 0 {
			log.Printf("icon check: %d/%d done, %d match", i+1, len(targets), len(matches))
		}
	}

	if err := saveJSON(a.profilePath, a.profileCache); err != nil {
		runErr = errors.Join(runErr, err)
	}
	if err := saveJSONIndent(opts.OutPath, matches); err != nil {
		return errors.Join(runErr, err)
	}
	missPath := strings.TrimSuffix(opts.OutPath, ".json") + ".unmatched.json"
	if err := saveJSONIndent(missPath, misses); err != nil {
		return errors.Join(runErr, err)
	}
	log.Printf("icon check: %d icons match -> %s (paste into overrides.json); %d differ or could not be compared -> %s",
		len(matches), opts.OutPath, len(misses), missPath)
	return runErr
}
