package main

// Keeps data/kknow_export.json up to date: the messages of the public kknow Telegram chat
// (-kknow-telegram-chat, default kknowcc), in the format of tdl's "chat export" (the file this
// used to come from), newest message first:
//
//	{"id": <chat id>, "messages": [{"id", "type", "file", "raw": {...}}, ...]}
//
// Only "raw.message" and the ids are read by the program (kknowtg.go, kknowthread.go), the other
// fields are kept so the file stays the same as a tdl export.
//
// Incremental: the newest message id in the file is the starting point. A run reads the chat
// from the newest message down to that id and puts the new messages in front. Messages that are
// already in the file are kept as they are (their views/forwards counts are not refreshed, and
// edits or deletions of old messages are not seen). To read everything again, delete the file.
//
// It uses the Telegram login of tgclient.go. The step runs in a normal run when Telegram is not
// switched off (-no-telegram) and the file exists already or config/telegram_chats.json does;
// -kknow-export-only runs just this step.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/telegram/query"
	"github.com/gotd/td/tg"

	"kk-author-scraper/internal/tgcore"
)

// kknowExportFile is kknow_export.json. Messages are kept as they are in the file.
type kknowExportFile struct {
	ID       int64             `json:"id"`
	Messages []json.RawMessage `json:"messages"`
}

// kknowExportMessage is one message the way tdl writes it.
type kknowExportMessage struct {
	ID   int            `json:"id"`
	Type string         `json:"type"`
	File string         `json:"file"`
	Raw  kknowExportRaw `json:"raw"`
}

type kknowExportRaw struct {
	Date          int    `json:"date"`
	Forwards      int    `json:"forwards"`
	FromID        *int64 `json:"from_id"`
	FromScheduled bool   `json:"from_scheduled"`
	GroupedID     *int64 `json:"grouped_id"`
	ID            int    `json:"id"`
	Mentioned     bool   `json:"mentioned"`
	Message       string `json:"message"`
	Noforwards    bool   `json:"noforwards"`
	PeerID        int64  `json:"peer_id"`
	Pinned        bool   `json:"pinned"`
	ReplyToMsgID  *int   `json:"reply_to_msg_id"`
	ReplyToTopID  *int   `json:"reply_to_top_id"`
	Silent        bool   `json:"silent"`
	Views         int    `json:"views"`
}

func kknowPeerID(p tg.PeerClass) int64 {
	switch v := p.(type) {
	case *tg.PeerChannel:
		return v.ChannelID
	case *tg.PeerUser:
		return v.UserID
	case *tg.PeerChat:
		return v.ChatID
	}
	return 0
}

// kknowExportOf converts a Telegram message. Service messages (no *tg.Message) are skipped by
// the caller, as tdl's export does.
func kknowExportOf(m *tg.Message) kknowExportMessage {
	e := kknowExportMessage{ID: m.ID, Type: "message"}
	if doc, ok := m.Media.(*tg.MessageMediaDocument); ok {
		if d, ok := doc.Document.(*tg.Document); ok {
			for _, at := range d.Attributes {
				if fn, ok := at.(*tg.DocumentAttributeFilename); ok {
					e.File = fn.FileName
				}
			}
		}
	}
	r := &e.Raw
	r.Date, r.Forwards, r.ID, r.Message, r.Views = m.Date, m.Forwards, m.ID, m.Message, m.Views
	r.FromScheduled, r.Mentioned, r.Noforwards, r.Pinned, r.Silent = m.FromScheduled, m.Mentioned, m.Noforwards, m.Pinned, m.Silent
	r.PeerID = kknowPeerID(m.PeerID)
	if from, ok := m.GetFromID(); ok {
		if id := kknowPeerID(from); id != 0 {
			r.FromID = &id
		}
	}
	if g, ok := m.GetGroupedID(); ok {
		r.GroupedID = &g
	}
	if h, ok := m.ReplyTo.(*tg.MessageReplyHeader); ok {
		if h.ReplyToMsgID != 0 {
			v := h.ReplyToMsgID
			r.ReplyToMsgID = &v
		}
		if h.ReplyToTopID != 0 {
			v := h.ReplyToTopID
			r.ReplyToTopID = &v
		}
	}
	return e
}

// newestKknowExportID is the highest message id in the file (0 when it is empty).
func newestKknowExportID(f *kknowExportFile) (int, error) {
	newest := 0
	for i, raw := range f.Messages {
		var m struct {
			ID int `json:"id"`
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			return 0, fmt.Errorf("message %d of the export: %w", i, err)
		}
		newest = max(newest, m.ID)
	}
	return newest, nil
}

// updateKknowExport reads the new messages of the chat and writes the export file.
func updateKknowExport(ctx context.Context, api *tg.Client, manager *peers.Manager, chat, path string) error {
	ident, _, err := parseTelegramChat(chat)
	if err != nil {
		return err
	}
	peer, err := tgcore.GetInputPeer(ctx, manager, ident)
	if err != nil {
		return fmt.Errorf("cannot open chat %s: %w", chat, err)
	}
	f := &kknowExportFile{}
	if err := loadJSON(path, f); err != nil {
		return fmt.Errorf("loading %s: %w", path, err)
	}
	newest, err := newestKknowExportID(f)
	if err != nil {
		return err
	}
	log.Printf("kknow-export: %s (%s), reading messages newer than #%d", chat, peer.VisibleName(), newest)

	var fresh []json.RawMessage // newest first, like the file
	read := 0
	it := query.NewQuery(api).Messages().GetHistory(peer.InputPeer()).BatchSize(100).Iter()
	for it.Next(ctx) {
		msg := it.Value().Msg
		if msg.GetID() <= newest {
			break
		}
		read++
		m, ok := msg.(*tg.Message)
		if !ok {
			continue
		}
		b, err := json.Marshal(kknowExportOf(m))
		if err != nil {
			return err
		}
		fresh = append(fresh, b)
		if f.ID == 0 {
			f.ID = kknowPeerID(m.PeerID)
		}
		if len(fresh)%1000 == 0 {
			log.Printf("kknow-export: %d new messages read (at #%d)", len(fresh), m.ID)
		}
	}
	if err := it.Err(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("reading %s: %w", chat, err)
	}
	if len(fresh) == 0 && len(f.Messages) > 0 {
		log.Printf("kknow-export: nothing new (%d messages in %s)", len(f.Messages), path)
		return nil
	}
	f.Messages = append(fresh, f.Messages...)
	if err := saveJSONIndent(path, f); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	log.Printf("kknow-export: %d new messages (%d in total) saved to %s", len(fresh), len(f.Messages), path)
	return nil
}

// kknowExportStep runs the update with the defaults filled in. Unless only is set, it is
// skipped when there is neither an export file nor a Telegram chat list (Telegram is not set up).
func kknowExportStep(exportPath, chat, configDir, chatsPath, sessionDir string, only bool) error {
	if chatsPath == "" {
		chatsPath = filepath.Join(configDir, "telegram_chats.json")
	}
	if !only {
		_, errExport := os.Stat(exportPath)
		_, errChats := os.Stat(chatsPath)
		if errors.Is(errExport, os.ErrNotExist) && errors.Is(errChats, os.ErrNotExist) {
			return nil
		}
	}
	if sessionDir == "" {
		sessionDir = os.Getenv("TELEGRAM_SESSION_DIR")
	}
	if sessionDir == "" {
		sessionDir = tgDefaultSessionDir
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	start := time.Now()
	err := tgRun(ctx, sessionDir, func(ctx context.Context, api *tg.Client, manager *peers.Manager) error {
		return updateKknowExport(ctx, api, manager, "https://t.me/"+chat, exportPath)
	})
	if err == nil {
		log.Printf("kknow-export: done in %s", time.Since(start).Round(time.Second))
	}
	return err
}
