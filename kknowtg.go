package main

// Links pixiv artworks mentioned on kknow.cc to the Telegram channel that mirrors the forum's
// card requests, for lookup.json.
//
// The pixiv artwork ids of every post of the card sharing thread are kept in
// cache/pixiv/kknow_artworks.json by kknowthread.go. Every lookup build (writeLookup) matches
// those posts to the Telegram export (kknow_export.json, messages[].raw.message such as
// "p1850   92041", where 92041 is the kknow post id; the lowest message id wins when a post has
// several) and adds telegram.posts[<artwork id>] = "<chat>/<message id>", i.e.
// https://t.me/<chat>/<message id>. Artworks that already have a Telegram entry from
// telegram_pixiv.json keep it. The same index also gives telegram.kknow = {chat, posts:
// {<kknow post id>: <message id>}}, which the extension uses to show a Telegram button on those
// posts on kknow.cc itself.

import (
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
)

const (
	kknowTgChat = "kknowcc"
)

var (
	// "p1850   92041" or "92041", on one of the first lines ("p457\n18278\nhttps://...").
	kknowTgLineRe = regexp.MustCompile(`^(?:p\d+\s+)?(\d{3,6})$`)
	// a post link written out in the message
	kknowTgPostLinkRe = regexp.MustCompile(`kknow\.cc/\S*?post-(\d+)|kk\.now\.cc/\S*?post-(\d+)`)
	// pixiv artwork links: /artworks/123, /en/artworks/123, member_illust.php?...illust_id=123
	kknowArtworkRes = []*regexp.Regexp{
		regexp.MustCompile(`pixiv\.net/(?:[a-z]{2}/)?artworks/(\d+)`),
		regexp.MustCompile(`pixiv\.net/member_illust\.php\?[^\s"'<>]*?illust_id=(\d+)`),
	}
)

type kknowTgMessages struct {
	Messages []struct {
		ID  int `json:"id"`
		Raw struct {
			Message string `json:"message"`
		} `json:"raw"`
	} `json:"messages"`
}

// kknowTgPostID returns the kknow post id a Telegram message is about ("" when it has none).
func kknowTgPostID(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r", ""), "\n")
	for i, l := range lines {
		if i >= 3 {
			break
		}
		if m := kknowTgLineRe.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			return m[1]
		}
	}
	if m := kknowTgPostLinkRe.FindStringSubmatch(text); m != nil {
		return m[1] + m[2]
	}
	return ""
}

// readKknowTgExport reads the Telegram export file.
func readKknowTgExport(path string) (*kknowTgMessages, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ex kknowTgMessages
	if err := json.Unmarshal(b, &ex); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &ex, nil
}

// kknowPixivArtworks lists the pixiv artwork ids in a piece of text (links and text), also
// looking at the text with HTML entities and percent-escapes decoded.
func kknowPixivArtworks(src string) []string {
	texts := []string{src, html.UnescapeString(src)}
	if d, err := url.PathUnescape(texts[1]); err == nil {
		texts = append(texts, d)
	}
	seen := map[string]bool{}
	var ids []string
	for _, t := range texts {
		for _, re := range kknowArtworkRes {
			for _, m := range re.FindAllStringSubmatch(t, -1) {
				if !seen[m[1]] {
					seen[m[1]] = true
					ids = append(ids, m[1])
				}
			}
		}
	}
	return ids
}

// kknowArtworkCache is cache/pixiv/kknow_artworks.json: kknow post id -> pixiv artwork ids.
type kknowArtworkCache struct {
	Posts map[string][]string `json:"posts"`
	// Thread is where the card sharing thread scrape stopped (kknowthread.go).
	Thread *kknowThreadState `json:"thread,omitempty"`
}

func kknowPostNumber(key string) string { return strings.TrimPrefix(key, "post-") }

// kknowTelegramPosts matches the cached kknow posts to the Telegram messages: pixiv artwork id
// -> lowest message id of the posts that mention it; noMessage counts the cached posts with
// artworks that have no message.
func kknowTelegramPosts(cache *kknowArtworkCache, idx map[string]int) (art map[string]int, noMessage int) {
	art = map[string]int{}
	for post, arts := range cache.Posts {
		if len(arts) == 0 {
			continue
		}
		msg, ok := idx[post]
		if !ok {
			noMessage++
			continue
		}
		for _, a := range arts {
			if old, ok := art[a]; !ok || msg < old {
				art[a] = msg
			}
		}
	}
	return art, noMessage
}

// addKknowTelegram adds telegram.posts[artwork] = "<chat>/<message id>"; an artwork that
// already has an entry keeps it.
func (l *Lookup) addKknowTelegram(chat string, art map[string]int) (added, kept int) {
	if len(art) == 0 {
		return 0, 0
	}
	if l.Telegram == nil {
		l.Telegram = &LookupTelegram{}
	}
	if l.Telegram.Posts == nil {
		l.Telegram.Posts = map[string]string{}
	}
	if l.Telegram.Users == nil {
		l.Telegram.Users = map[string]string{}
	}
	for a, msg := range art {
		if _, ok := l.Telegram.Posts[a]; ok {
			kept++
			continue
		}
		l.Telegram.Posts[a] = chat + "/" + strconv.Itoa(msg)
		added++
	}
	return added, kept
}

// addKknowPosts adds telegram.kknow: kknow post id -> message id of the public chat.
func (l *Lookup) addKknowPosts(chat string, idx map[string]int) int {
	if len(idx) == 0 || chat == "" {
		return 0
	}
	if l.Telegram == nil {
		l.Telegram = &LookupTelegram{Posts: map[string]string{}, Users: map[string]string{}}
	}
	if l.Telegram.Posts == nil {
		l.Telegram.Posts = map[string]string{}
	}
	if l.Telegram.Users == nil {
		l.Telegram.Users = map[string]string{}
	}
	posts := make(map[string]int, len(idx))
	for id, msg := range idx {
		posts[id] = msg
	}
	l.Telegram.KKnow = &LookupKknow{Chat: chat, Posts: posts}
	return len(posts)
}
