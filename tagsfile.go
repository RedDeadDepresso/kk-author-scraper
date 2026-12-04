package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// ---------------------------------------------------------------------------
// cache/pixiv/tags.json
//
// In memory the tags of an account are PixivTag values (pixivtags.go). On disk they are kept
// small, because the file holds ~370k tag uses of which only ~86k tags are distinct, and the
// translations ("names") belong to the tag, not to the account that used it:
//
//	{
//	"names":{
//	"コイカツ!":["Koikatsu!"],
//	...
//	},
//	"users":{
//	"123":{"tags":[["コイカツ!",49],["Pose",3]],"with_session":true,"checked_at":"..."},
//	...
//	}
//	}
//
// A tag is [tag, count]. Its translations come from the "names" table. A third element,
// [tag, count, names], replaces the table's translations for that one use; it is only written
// when the account's translations differ from the table's (which holds the most common
// translations of the tag; a tag that is usually untranslated is not in the table).
//
// Every account and every table row is on its own line, so a change to one account or one
// tag only changes one line in a diff. The older format (account -> {"tags":[{"tag":...,
// "count":...,"names":[...]}]}) is still read, and rewritten in this one on the next save.
// ---------------------------------------------------------------------------

// diskTag is one tag use as written in tags.json.
type diskTag struct {
	Tag      string
	Count    int
	Names    []string
	Override bool // the third element is present
}

func (t diskTag) MarshalJSON() ([]byte, error) {
	parts := []any{t.Tag, t.Count}
	if t.Override {
		n := t.Names
		if n == nil {
			n = []string{}
		}
		parts = append(parts, n)
	}
	return json.Marshal(parts)
}

func (t *diskTag) UnmarshalJSON(b []byte) error {
	var parts []json.RawMessage
	if err := json.Unmarshal(b, &parts); err != nil {
		return err
	}
	if len(parts) < 2 || len(parts) > 3 {
		return fmt.Errorf("bad tag %s: want [tag, count] or [tag, count, names]", b)
	}
	*t = diskTag{}
	if err := json.Unmarshal(parts[0], &t.Tag); err != nil {
		return fmt.Errorf("bad tag %s: %w", b, err)
	}
	if err := json.Unmarshal(parts[1], &t.Count); err != nil {
		return fmt.Errorf("bad tag %s: %w", b, err)
	}
	if len(parts) == 3 {
		t.Override = true
		if err := json.Unmarshal(parts[2], &t.Names); err != nil {
			return fmt.Errorf("bad tag %s: %w", b, err)
		}
	}
	return nil
}

// diskTagsEntry is one account as written in tags.json.
type diskTagsEntry struct {
	Tags        []diskTag `json:"tags"`
	Error       string    `json:"error,omitempty"`
	WithSession bool      `json:"with_session"`
	CheckedAt   string    `json:"checked_at"`
}

// namesKey identifies a list of translations; no translations is "".
func namesKey(names []string) string {
	if len(names) == 0 {
		return ""
	}
	b, _ := json.Marshal(names)
	return string(b)
}

// loadTagsFile reads tags.json (either format) into *dst. A missing or empty file is fine.
func loadTagsFile(path string, dst *map[string]PixivTagsEntry) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return nil
	}
	if *dst == nil {
		*dst = map[string]PixivTagsEntry{}
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		return err
	}
	usersRaw, isNew := top["users"] // account ids are digits, so "users" is never an account
	if !isNew {
		return json.Unmarshal(b, dst) // the older format
	}
	var names map[string][]string
	if raw, ok := top["names"]; ok {
		if err := json.Unmarshal(raw, &names); err != nil {
			return fmt.Errorf("tags names table: %w", err)
		}
	}
	var users map[string]diskTagsEntry
	if err := json.Unmarshal(usersRaw, &users); err != nil {
		return err
	}
	for id, d := range users {
		e := PixivTagsEntry{Tags: make([]PixivTag, 0, len(d.Tags)), Error: d.Error, WithSession: d.WithSession, CheckedAt: d.CheckedAt}
		for _, t := range d.Tags {
			n := names[t.Tag]
			if t.Override {
				n = t.Names
			}
			var cp []string
			if len(n) > 0 {
				cp = append(cp, n...)
			}
			e.Tags = append(e.Tags, PixivTag{Tag: t.Tag, Count: t.Count, Names: cp})
		}
		(*dst)[id] = e
	}
	return nil
}

// saveTagsFile writes m to path in the format described above.
func saveTagsFile(path string, m map[string]PixivTagsEntry) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// the translations of every tag, and the most common one of each
	type variant struct {
		names []string
		n     int
	}
	variants := map[string]map[string]*variant{} // tag -> namesKey -> variant
	for _, e := range m {
		for _, t := range e.Tags {
			k := namesKey(t.Names)
			vs := variants[t.Tag]
			if vs == nil {
				vs = map[string]*variant{}
				variants[t.Tag] = vs
			}
			if v := vs[k]; v != nil {
				v.n++
			} else {
				vs[k] = &variant{names: t.Names, n: 1}
			}
		}
	}
	canonKey := make(map[string]string, len(variants)) // tag -> namesKey of its table row ("" = none)
	table := map[string][]string{}
	for tag, vs := range variants {
		best, bestN := "", -1
		for k, v := range vs {
			if v.n > bestN || (v.n == bestN && k < best) {
				best, bestN = k, v.n
			}
		}
		canonKey[tag] = best
		if best != "" {
			table[tag] = vs[best].names
		}
	}

	var buf bytes.Buffer
	writeRows := func(keys []string, row func(k string) ([]byte, error)) error {
		for i, k := range keys {
			kb, err := json.Marshal(k)
			if err != nil {
				return err
			}
			vb, err := row(k)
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
		return nil
	}
	tagKeys := make([]string, 0, len(table))
	for k := range table {
		tagKeys = append(tagKeys, k)
	}
	sort.Strings(tagKeys)
	buf.WriteString("{\n\"names\":{\n")
	if err := writeRows(tagKeys, func(k string) ([]byte, error) { return json.Marshal(table[k]) }); err != nil {
		return err
	}
	buf.WriteString("},\n\"users\":{\n")
	ids := make([]string, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	err := writeRows(ids, func(id string) ([]byte, error) {
		e := m[id]
		d := diskTagsEntry{Tags: make([]diskTag, 0, len(e.Tags)), Error: e.Error, WithSession: e.WithSession, CheckedAt: e.CheckedAt}
		for _, t := range e.Tags {
			dt := diskTag{Tag: t.Tag, Count: t.Count}
			if namesKey(t.Names) != canonKey[t.Tag] {
				dt.Override, dt.Names = true, t.Names
			}
			d.Tags = append(d.Tags, dt)
		}
		return json.Marshal(d)
	})
	if err != nil {
		return err
	}
	buf.WriteString("}\n}\n")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
