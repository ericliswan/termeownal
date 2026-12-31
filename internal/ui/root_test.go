// termeownal — a terminal client for Instagram DMs.
// Copyright (C) 2026 ericliswan
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program. If not, see <https://www.gnu.org/licenses/>.

package ui

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/exp/golden"
	"github.com/charmbracelet/x/exp/teatest/v2"

	"termeownal/internal/backend/fake"
	"termeownal/internal/core"
	"termeownal/internal/ui/composer"
)

var testNow = time.Date(2026, 10, 28, 15, 0, 0, 0, time.UTC)

func clock() time.Time { return testNow }

// backendActions runs Actions synchronously against a backend, like app does.
// Each History call is counted in loads, each Send recorded in sent, each
// MarkRead in read and each Typing in typing; while sendErr is set, Send
// fails with it.
type backendActions struct {
	b       core.Backend
	sendErr error
	// reactErr, while set, fails React.
	reactErr error
	// reacted and removed are the last React call's arguments.
	reacted string
	removed bool
	// changeErr, while set, fails Edit, Unsend, Mute and AcceptRequest.
	changeErr error
	loads     int
	sent      []core.Message
	read      []core.Message
	typing    []core.Typing
	notified  []string // "title: body" per Notify call
	searches  []string // the query of each SearchUsers call
	// searchErr and startErr, while set, fail SearchUsers and StartDM.
	searchErr, startErr error
}

func (a *backendActions) History(thread core.ThreadID, before core.MessageID, n int) tea.Cmd {
	return func() tea.Msg {
		a.loads++
		msgs, more, err := a.b.History(context.Background(), thread, before, n)
		return HistoryMsg{Thread: thread, Before: before, Messages: msgs, More: more, Err: err}
	}
}

func (a *backendActions) NewOTID() string { return a.b.NewOTID() }

func (a *backendActions) Send(m core.Message) tea.Cmd {
	return func() tea.Msg {
		a.sent = append(a.sent, m)
		err := a.sendErr
		if err == nil {
			err = a.b.Send(context.Background(), m.Thread, m.Text, m.OTID, m.ReplyTo.ID)
		}
		return SentMsg{Message: m, Err: err}
	}
}

func (a *backendActions) MarkRead(upTo core.Message) tea.Cmd {
	return func() tea.Msg {
		a.read = append(a.read, upTo)
		if err := a.b.MarkRead(context.Background(), upTo); err != nil {
			return ErrorMsg{Err: err}
		}
		return nil
	}
}

func (a *backendActions) Typing(thread core.ThreadID, active bool) tea.Cmd {
	return func() tea.Msg {
		a.typing = append(a.typing, core.Typing{Thread: thread, Active: active})
		return nil
	}
}

func (a *backendActions) React(thread core.ThreadID, msg core.MessageID, emoji string, remove bool) tea.Cmd {
	return func() tea.Msg {
		a.reacted, a.removed = emoji, remove
		err := a.reactErr
		if err == nil {
			err = a.b.React(context.Background(), thread, msg, emoji, remove)
		}
		if err != nil {
			return ErrorMsg{Err: err}
		}
		return nil
	}
}

func (a *backendActions) Edit(thread core.ThreadID, msg core.MessageID, text string) tea.Cmd {
	return a.call(func() error { return a.b.Edit(context.Background(), thread, msg, text) })
}

func (a *backendActions) Unsend(thread core.ThreadID, msg core.MessageID) tea.Cmd {
	return a.call(func() error { return a.b.Unsend(context.Background(), thread, msg) })
}

func (a *backendActions) Mute(thread core.ThreadID, muted bool) tea.Cmd {
	return a.call(func() error { return a.b.Mute(context.Background(), thread, muted) })
}

func (a *backendActions) AcceptRequest(thread core.ThreadID) tea.Cmd {
	return a.call(func() error { return a.b.AcceptRequest(context.Background(), thread) })
}

func (a *backendActions) Notify(title, body string) tea.Cmd {
	return func() tea.Msg {
		a.notified = append(a.notified, title+": "+body)
		return nil
	}
}

func (a *backendActions) SearchUsers(query string) tea.Cmd {
	return func() tea.Msg {
		a.searches = append(a.searches, query)
		if a.searchErr != nil {
			return SearchMsg{Query: query, Err: a.searchErr}
		}
		users, err := a.b.SearchUsers(context.Background(), query)
		return SearchMsg{Query: query, Users: users, Err: err}
	}
}

func (a *backendActions) StartDM(with core.User) tea.Cmd {
	return func() tea.Msg {
		if a.startErr != nil {
			return DMStartedMsg{Err: a.startErr}
		}
		t, err := a.b.StartDM(context.Background(), with)
		return DMStartedMsg{Thread: t, Err: err}
	}
}

func (a *backendActions) call(f func() error) tea.Cmd {
	return func() tea.Msg {
		err := a.changeErr
		if err == nil {
			err = f()
		}
		if err != nil {
			return ErrorMsg{Err: err}
		}
		return nil
	}
}

func newFake(t *testing.T) *fake.Backend {
	t.Helper()
	b := fake.New(fake.Options{Now: clock})
	step, err := fake.Authenticator{}.Submit(context.Background(), map[string]string{"username": "u", "password": "p"})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Restore(context.Background(), core.Session{Auth: step.Result.Auth}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	return b
}

// snapshot is the SnapshotMsg app sends once the backend's snapshot is stored.
func snapshot(t *testing.T, b core.Backend) SnapshotMsg {
	t.Helper()
	me, threads, err := b.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return SnapshotMsg{Me: me, Threads: threads}
}

// harness drives a Model by hand, running each returned command to
// completion before the next message. Timers are held in timeouts until
// expire delivers them.
type harness struct {
	t        *testing.T
	b        *fake.Backend
	act      *backendActions
	m        Model
	timeouts []tea.Msg
}

func newHarness(t *testing.T, w, h int) *harness {
	t.Helper()
	b := newFake(t)
	act := &backendActions{b: b}
	hs := &harness{t: t, b: b, act: act, m: New(act, clock)}
	hs.m.tick = func(_ time.Duration, fire func(time.Time) tea.Msg) tea.Cmd {
		return func() tea.Msg { return timer{fire(testNow)} }
	}
	hs.do(tea.WindowSizeMsg{Width: w, Height: h})
	hs.do(snapshot(t, b))
	return hs
}

func (h *harness) do(msg tea.Msg) {
	h.t.Helper()
	m, cmd := h.m.Update(msg)
	h.m = m.(Model)
	h.run(cmd)
}

func (h *harness) run(cmd tea.Cmd) {
	h.t.Helper()
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case nil, tea.QuitMsg:
	case timer:
		h.timeouts = append(h.timeouts, msg.msg)
	case tea.BatchMsg:
		for _, c := range msg {
			h.run(c)
		}
	default:
		h.do(msg)
	}
}

func (h *harness) press(keys ...string) {
	h.t.Helper()
	special := map[string]tea.KeyPressMsg{
		"enter":     {Code: tea.KeyEnter},
		"esc":       {Code: tea.KeyEscape},
		"tab":       {Code: tea.KeyTab},
		"shift+tab": {Code: tea.KeyTab, Mod: tea.ModShift},
		"pgup":      {Code: tea.KeyPgUp},
		"backspace": {Code: tea.KeyBackspace},
		"up":        {Code: tea.KeyUp},
		"down":      {Code: tea.KeyDown},
		"ctrl+n":    {Code: 'n', Mod: tea.ModCtrl},
	}
	for _, k := range keys {
		if msg, ok := special[k]; ok {
			h.do(msg)
			continue
		}
		for _, r := range k {
			h.do(tea.KeyPressMsg{Code: r, Text: string(r)})
		}
	}
}

// timer wraps a timer's message, so run holds it.
type timer struct{ msg tea.Msg }

// expire delivers the held timers' messages, as if their time had passed.
func (h *harness) expire() {
	h.t.Helper()
	msgs := h.timeouts
	h.timeouts = nil
	for _, msg := range msgs {
		h.do(msg)
	}
}

func (h *harness) openMessages(text string) []core.Message {
	h.t.Helper()
	id, ok := h.m.chat.Thread()
	if !ok {
		h.t.Fatal("no thread open")
	}
	var out []core.Message
	for _, msg := range h.m.threads[id].Messages {
		if msg.Text == text {
			out = append(out, msg)
		}
	}
	return out
}

// wantOne fails unless the open thread has one message with text, in state.
func (h *harness) wantOne(text string, state core.SendState) core.Message {
	h.t.Helper()
	msgs := h.openMessages(text)
	if len(msgs) != 1 || msgs[0].State != state {
		h.t.Fatalf("messages %q = %+v, want one in state %d\n%s", text, msgs, state, h.screen())
	}
	return msgs[0]
}

func (h *harness) screen() string { return ansi.Strip(h.m.View().Content) }

// nextEvent returns the next live event that isn't a SeqAdvanced.
func (h *harness) nextEvent() core.Event {
	h.t.Helper()
	for {
		select {
		case ev := <-h.b.Events():
			if _, ok := ev.(core.SeqAdvanced); !ok {
				return ev
			}
		case <-time.After(5 * time.Second):
			h.t.Fatal("no event from the backend")
		}
	}
}

func TestScreens(t *testing.T) {
	t.Run("threads", func(t *testing.T) {
		h := newHarness(t, 100, 30)
		h.do(core.StatusChanged{Status: core.Connected})
		golden.RequireEqual(t, h.screen())
	})
	t.Run("open thread", func(t *testing.T) {
		h := newHarness(t, 100, 30)
		h.press("j", "enter")
		golden.RequireEqual(t, h.screen())
	})
	t.Run("reply", func(t *testing.T) {
		h := newHarness(t, 100, 30)
		h.press("j", "enter", "shift+tab", "k", "r")
		golden.RequireEqual(t, h.screen())
	})
	t.Run("emoji", func(t *testing.T) {
		h := newHarness(t, 100, 30)
		h.press("j", "enter", "love :hea")
		golden.RequireEqual(t, h.screen())
	})
	t.Run("react", func(t *testing.T) {
		h := newHarness(t, 100, 30)
		h.press("j", "enter", "shift+tab", "k", "e")
		golden.RequireEqual(t, h.screen())
	})
	t.Run("edit", func(t *testing.T) {
		h := newHarness(t, 100, 30)
		h.sendOwn("first")
		h.press("d", "y")
		h.press("tab", "second", "enter")
		h.do(h.nextEvent())
		h.do(h.nextEvent())
		h.press("shift+tab", "E", "!", "enter", "shift+tab", "E")
		golden.RequireEqual(t, h.screen())
	})
	t.Run("help", func(t *testing.T) {
		h := newHarness(t, 100, 30)
		h.press("?")
		golden.RequireEqual(t, h.screen())
	})
	t.Run("new message", func(t *testing.T) {
		h := newHarness(t, 100, 30)
		h.press("ctrl+n", "priya")
		h.expire()
		h.press("down")
		golden.RequireEqual(t, h.screen())
	})
	t.Run("requests", func(t *testing.T) {
		h := newHarness(t, 100, 30)
		h.press("R", "enter")
		golden.RequireEqual(t, h.screen())
	})
	t.Run("filter", func(t *testing.T) {
		h := newHarness(t, 100, 30)
		h.press("/", "PRI")
		golden.RequireEqual(t, h.screen())
	})
	t.Run("members", func(t *testing.T) {
		h := newHarness(t, 100, 30)
		h.press("j", "M")
		golden.RequireEqual(t, h.screen())
	})
	t.Run("too small", func(t *testing.T) {
		h := newHarness(t, 59, 20)
		golden.RequireEqual(t, h.screen())
	})
}

func TestSendShowsLocalCopyUntilEcho(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "hello", "enter")
	local := h.wantOne("hello", core.Sending)
	if !strings.Contains(h.screen(), "sending…") {
		t.Fatalf("local copy not shown as sending:\n%s", h.screen())
	}
	echo := h.nextEvent().(core.MessageAdded)
	if echo.Message.OTID != local.OTID {
		t.Fatalf("echo OTID = %q, want %q", echo.Message.OTID, local.OTID)
	}
	h.do(echo)
	h.wantOne("hello", core.Sent)
	h.expire()
	h.wantOne("hello", core.Sent)
	if strings.Contains(h.screen(), "sending…") || strings.Contains(h.screen(), "not sent") {
		t.Fatalf("echoed message still shows a send state:\n%s", h.screen())
	}
}

func TestReplyToSelectedMessage(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "shift+tab", "k")
	target, ok := h.m.chat.Selected()
	if !ok || target.State != core.Sent {
		t.Fatalf("selected = %+v, %v; want a sent message", target, ok)
	}
	h.press("r")
	if h.m.focus != paneComposer || h.m.reply.ID != target.ID {
		t.Fatalf("after r: focus %d, reply %+v; want the composer replying to %s", h.m.focus, h.m.reply, target.ID)
	}
	if !strings.Contains(h.screen(), "↪ Replying to ") {
		t.Fatalf("no reply line above the composer:\n%s", h.screen())
	}
	if newest := h.m.threads[target.Thread].Messages; !strings.Contains(h.screen(), newest[len(newest)-1].Text) {
		t.Fatalf("the taller composer hid the newest message:\n%s", h.screen())
	}

	h.press("answer", "enter")
	if h.m.reply.ID != "" || strings.Contains(h.screen(), "Replying to") {
		t.Fatalf("reply not cleared after sending:\n%s", h.screen())
	}
	if got := h.act.sent[len(h.act.sent)-1].ReplyTo.ID; got != target.ID {
		t.Fatalf("sent reply to %q, want %q", got, target.ID)
	}
	h.wantOne("answer", core.Sending)
	h.do(h.nextEvent())
	if msg := h.wantOne("answer", core.Sent); msg.ReplyTo.ID != target.ID {
		t.Fatalf("echo replies to %q, want %q", msg.ReplyTo.ID, target.ID)
	}
	if !strings.Contains(h.screen(), "↪ ") {
		t.Fatalf("reply shown without its quote:\n%s", h.screen())
	}
}

func TestEmojiSuggestionsTakeTabAndEsc(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "love :hea")
	if !strings.Contains(h.screen(), ":heart:") {
		t.Fatalf("no emoji suggestions:\n%s", h.screen())
	}
	id, _ := h.m.chat.Thread()
	if msgs := h.m.threads[id].Messages; !strings.Contains(h.screen(), msgs[len(msgs)-1].Text) {
		t.Fatalf("the taller composer hid the newest message:\n%s", h.screen())
	}
	h.press("esc")
	if h.m.focus != paneComposer || strings.Contains(h.screen(), ":heart:") {
		t.Fatalf("esc: focus %d; want the composer, suggestions closed\n%s", h.m.focus, h.screen())
	}
	h.press("r", "tab")
	if h.m.focus != paneComposer {
		t.Fatalf("tab with suggestions moved focus to %d", h.m.focus)
	}
	h.press("enter")
	if got := h.act.sent[len(h.act.sent)-1].Text; got != "love ❤️" {
		t.Fatalf("sent %q, want %q", got, "love ❤️")
	}
	h.press("tab")
	if h.m.focus == paneComposer {
		t.Fatal("tab without suggestions kept the focus")
	}
}

func (h *harness) selectedReactions() []core.Reaction {
	h.t.Helper()
	sel, ok := h.m.chat.Selected()
	if !ok {
		h.t.Fatal("no message selected")
	}
	for _, msg := range h.m.threads[sel.Thread].Messages {
		if msg.ID == sel.ID {
			return msg.Reactions
		}
	}
	h.t.Fatalf("selected message %s not loaded", sel.ID)
	return nil
}

// own is the user's reaction in rs, or "".
func (h *harness) own(rs []core.Reaction) string {
	for _, r := range rs {
		if r.User == h.m.me.ID {
			return r.Emoji
		}
	}
	return ""
}

func TestReactToSelectedMessage(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "shift+tab", "k", "e", "enter")
	if got := h.own(h.selectedReactions()); got != "❤️" {
		t.Fatalf("own reaction = %q before the echo, want ❤️", got)
	}
	if strings.Contains(h.screen(), "Esc cancel") {
		t.Fatalf("picker still open:\n%s", h.screen())
	}
	added := h.nextEvent().(core.ReactionAdded)
	h.do(added)
	h.do(added) // delivered twice
	if rs := h.selectedReactions(); h.own(rs) != "❤️" || len(slices.DeleteFunc(slices.Clone(rs), func(r core.Reaction) bool { return r.User != h.m.me.ID })) != 1 {
		t.Fatalf("reactions after the echo = %+v, want one ❤️ of the user's", rs)
	}

	h.press("e", "joy", "enter")
	if got := h.own(h.selectedReactions()); got != "😂" {
		t.Fatalf("own reaction = %q, want 😂 replacing ❤️", got)
	}
	h.do(h.nextEvent())

	h.press("e", "joy", "enter") // the same again removes it
	if got := h.own(h.selectedReactions()); got != "" {
		t.Fatalf("own reaction = %q, want it removed", got)
	}
	if ev, ok := h.nextEvent().(core.ReactionRemoved); !ok || ev.User != h.m.me.ID {
		t.Fatalf("event = %+v, want the user's removal", ev)
	}
}

// Instagram echoes a heart without the U+FE0F the picker's ❤️ has; picking
// the heart again must still remove it, naming it as Instagram stored it.
func TestUnreactVariationSelector(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "shift+tab", "k")
	sel, _ := h.m.chat.Selected()
	h.do(core.ReactionAdded{Thread: sel.Thread, Message: sel.ID, Reaction: core.Reaction{User: h.m.me.ID, Emoji: "❤", ID: "mid.$r"}})
	h.press("e", "enter")
	if got := h.own(h.selectedReactions()); got != "" {
		t.Fatalf("own reaction = %q, want it removed", got)
	}
	if h.act.reacted != "❤" || !h.act.removed {
		t.Fatalf("React(%q, remove=%v), want a removal of ❤", h.act.reacted, h.act.removed)
	}
}

func TestReactEscCancels(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "shift+tab", "k")
	before := h.selectedReactions()
	h.press("e", "esc")
	if strings.Contains(h.screen(), "Esc cancel") || len(h.selectedReactions()) != len(before) {
		t.Fatalf("Esc didn't just close the picker:\n%s", h.screen())
	}
	if h.m.focus != paneChat {
		t.Fatalf("focus = %d after Esc in the picker, want the messages pane", h.m.focus)
	}
}

func TestReactErrorRestores(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "shift+tab", "k", "e", "enter")
	h.do(h.nextEvent())
	h.act.reactErr = errors.New("react: boom")
	h.press("e", "joy", "enter")
	if got := h.own(h.selectedReactions()); got != "❤️" {
		t.Fatalf("own reaction = %q after a failure, want ❤️ back", got)
	}
	if !strings.Contains(h.screen(), "boom") {
		t.Fatalf("error not shown:\n%s", h.screen())
	}
}

func TestOthersReactions(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "shift+tab", "k")
	sel, _ := h.m.chat.Selected()
	other := h.m.threads[sel.Thread].Members[0].ID
	add := func(e string) {
		h.do(core.ReactionAdded{Thread: sel.Thread, Message: sel.ID, Reaction: core.Reaction{User: other, Emoji: e, ID: "r" + e}})
	}
	theirs := func() string {
		for _, r := range h.selectedReactions() {
			if r.User == other {
				return r.Emoji
			}
		}
		return ""
	}
	add("😮")
	add("\x1b[2J👍")
	if got := theirs(); got != "[2J👍" {
		t.Fatalf("their reaction = %q, want the cleaned 👍 replacing 😮", got)
	}
	if !strings.Contains(h.screen(), "👍") {
		t.Fatalf("reaction not shown:\n%s", h.screen())
	}
	h.do(core.ReactionRemoved{Thread: sel.Thread, Message: sel.ID, User: other})
	if got := theirs(); got != "" {
		t.Fatalf("their reaction = %q after removal, want none", got)
	}
}

func TestEscCancelsReplyFirst(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "shift+tab", "r", "esc")
	if h.m.reply.ID != "" || h.m.focus != paneComposer {
		t.Fatalf("first esc: reply %+v, focus %d; want no reply, composer", h.m.reply, h.m.focus)
	}
	h.press("esc")
	if h.m.focus != paneThreads {
		t.Fatalf("second esc: focus %d, want the thread list", h.m.focus)
	}
}

func TestOpeningAnotherThreadDropsReply(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "shift+tab", "r", "tab", "j", "enter")
	if h.m.reply.ID != "" {
		t.Fatalf("reply %+v kept after opening another thread", h.m.reply)
	}
}

func TestReplyKeyIgnoresMessageStillSending(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "pending", "enter") // the echo stays queued
	h.press("shift+tab", "r")
	if h.m.reply.ID != "" || h.m.focus != paneChat || len(h.act.sent) != 1 {
		t.Fatalf("r on a sending message: reply %+v, focus %d, %d sends", h.m.reply, h.m.focus, len(h.act.sent))
	}
}

func TestSeenFollowsReceipts(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "read me", "enter")
	echo := h.nextEvent().(core.MessageAdded)
	h.do(echo)
	if strings.Contains(h.screen(), "Seen") {
		t.Fatalf("Seen before any receipt:\n%s", h.screen())
	}
	st := h.m.threads[echo.Message.Thread]
	reader := st.Members[0].ID
	h.do(core.ReadReceipt{Thread: st.ID, User: reader, UpTo: echo.Message.At})
	if !strings.Contains(h.screen(), "Seen") {
		t.Fatalf("no Seen after a receipt:\n%s", h.screen())
	}

	// A late receipt, or a thread with older watermarks, doesn't undo it.
	h.do(core.ReadReceipt{Thread: st.ID, User: reader, UpTo: echo.Message.At.Add(-time.Hour)})
	stale := st.Thread
	stale.Messages, stale.ReadUpTo = nil, nil
	h.do(core.ThreadUpdated{Thread: stale})
	if !strings.Contains(h.screen(), "Seen") {
		t.Fatalf("Seen lost to an older watermark:\n%s", h.screen())
	}

	// A newer message from the user hasn't been seen yet. (The fake's clock
	// is fixed, so it's added by hand.)
	later := echo.Message
	later.ID, later.OTID, later.Text, later.At = "later", "", "again", later.At.Add(time.Second)
	h.do(core.MessageAdded{Message: later})
	if strings.Contains(h.screen(), "Seen") {
		t.Fatalf("Seen under an unread message:\n%s", h.screen())
	}
}

func TestOthersTyping(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter")
	id, _ := h.m.chat.Thread()
	who := h.m.threads[id].Members[0].ID
	start := core.Typing{Thread: id, User: who, Active: true}
	typing := func(want bool, when string) {
		t.Helper()
		if got := strings.Contains(h.screen(), "is typing…"); got != want {
			t.Fatalf("%s: typing shown = %t\n%s", when, got, h.screen())
		}
	}

	h.do(start)
	typing(true, "after a start")
	h.do(core.Typing{Thread: id, User: who})
	typing(false, "after a stop")

	h.do(start)
	h.do(core.MessageAdded{Message: core.Message{ID: "typed", Thread: id, Sender: who, At: testNow, Text: "hi"}})
	typing(false, "after their message")

	// Each start shows it for typingShown; an older start's timer doesn't
	// end a newer one.
	h.timeouts = nil
	h.do(start)
	h.do(start)
	h.do(h.timeouts[0])
	typing(true, "after the first start's timer")
	h.do(h.timeouts[1])
	typing(false, "after the last start's timer")
}

func TestTellsThreadWhileTyping(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter")
	id, _ := h.m.chat.Thread()
	var want []core.Typing
	told := func(active bool, when string) {
		t.Helper()
		want = append(want, core.Typing{Thread: id, Active: active})
		if !slices.Equal(h.act.typing, want) {
			t.Fatalf("%s: typing calls %+v, want %+v", when, h.act.typing, want)
		}
	}

	h.press("hi")
	told(true, "typing (once, as the clock hasn't moved)")
	h.press("enter")
	told(false, "after sending")

	h.timeouts = nil
	h.press("ab")
	told(true, "typing again")
	h.do(h.timeouts[0])
	if len(h.act.typing) != len(want) {
		t.Fatalf("stopped by an older edit's idle timer: %+v", h.act.typing)
	}
	h.do(h.timeouts[1])
	told(false, "after typingIdle")

	h.press("c")
	told(true, "typing after the idle stop")
	h.press("backspace", "backspace", "backspace")
	told(false, "after clearing the text")

	h.press("d", "esc", "j", "enter")
	want = append(want, core.Typing{Thread: id, Active: true})
	told(false, "after typing, then switching threads")
}

func TestEchoAfterTimeoutReplacesFailedCopy(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "late", "enter")
	h.expire()
	h.wantOne("late", core.SendFailed)
	if !strings.Contains(h.screen(), "✗ not sent · r to retry") {
		t.Fatalf("failed message not marked:\n%s", h.screen())
	}
	h.do(h.nextEvent())
	h.wantOne("late", core.Sent)
}

func TestRetryReusesOTID(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "never", "enter")
	echo := h.nextEvent() // held back: as far as the UI knows, it never came
	h.expire()
	h.wantOne("never", core.SendFailed)

	h.press("shift+tab", "r")
	h.wantOne("never", core.Sending)
	if len(h.act.sent) != 2 || h.act.sent[1].OTID != h.act.sent[0].OTID {
		t.Fatalf("sends = %+v, want the same OTID twice", h.act.sent)
	}
	h.do(echo)
	h.wantOne("never", core.Sent)
}

func TestDuplicateEchoChangesNothing(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "twice", "enter")
	echo := h.nextEvent()
	h.do(echo)
	h.do(echo)
	h.wantOne("twice", core.Sent)
}

func TestSendErrorMarksFailed(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.act.sendErr = errors.New("boom")
	h.press("enter", "oops", "enter")
	h.wantOne("oops", core.SendFailed)
	if !strings.Contains(h.screen(), "boom") {
		t.Fatalf("send error not shown:\n%s", h.screen())
	}
	for _, msg := range h.timeouts {
		if _, ok := msg.(echoTimeoutMsg); ok {
			t.Fatal("echo timeout started for a failed send")
		}
	}

	h.act.sendErr = nil
	h.press("shift+tab", "r")
	h.do(h.nextEvent())
	h.wantOne("oops", core.Sent)
}

func TestSendsOneAtATimeInOrder(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter")
	m, first := h.m.Update(composer.SubmitMsg{Text: "one"})
	m, second := m.(Model).Update(composer.SubmitMsg{Text: "two"})
	h.m = m.(Model)
	if second != nil {
		t.Fatal("second send started while the first was in flight")
	}
	h.run(first)
	if len(h.act.sent) != 2 || h.act.sent[0].Text != "one" || h.act.sent[1].Text != "two" {
		t.Fatalf("sends = %+v, want one then two", h.act.sent)
	}
	if len(h.m.outbox) != 0 {
		t.Fatalf("outbox = %+v after both were sent", h.m.outbox)
	}
}

func TestCachedLocalCopyDoesntOverride(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "cached", "enter")
	id, _ := h.m.chat.Thread()
	stale := h.wantOne("cached", core.Sending)
	h.expire()

	// History read the local copy from the cache before the UI failed it.
	page := slices.Clone(h.m.threads[id].Messages)
	stale.State = core.Sending
	h.do(HistoryMsg{Thread: id, Messages: append(page, stale), More: true})
	h.wantOne("cached", core.SendFailed)

	// Or before the echo was stored.
	h.do(h.nextEvent())
	h.do(HistoryMsg{Thread: id, Messages: append(page, stale), More: true})
	h.wantOne("cached", core.Sent)
}

func TestMessageAddedTwiceChangesNothing(t *testing.T) {
	h := newHarness(t, 100, 30)
	id, _ := h.m.list.Selected()
	msg := core.MessageAdded{Message: core.Message{ID: "mid.twice", Thread: id, Sender: 101, At: testNow, Text: "hi"}}
	h.do(msg)
	n := len(h.m.threads[id].Messages)
	h.do(msg)
	if got := len(h.m.threads[id].Messages); got != n {
		t.Fatalf("messages = %d after replay, want %d", got, n)
	}
}

func TestSnapshotAcrossAGapDropsOlderMessages(t *testing.T) {
	h := newHarness(t, 100, 30)
	id, _ := h.m.list.Selected()
	n := len(h.m.threads[id].Messages)
	h.do(snapshot(t, h.b))
	if got := len(h.m.threads[id].Messages); got != n {
		t.Fatalf("messages = %d after the same snapshot again, want %d", got, n)
	}

	h.m.threads[id].more = false
	th := h.m.threads[id].Thread
	th.Messages = []core.Message{{ID: "mid.after-gap", Thread: id, Sender: 101, At: testNow.Add(time.Hour), Text: "new"}}
	for range 2 {
		h.do(SnapshotMsg{Me: h.m.me, Threads: []core.Thread{th}})
		if msgs := h.m.threads[id].Messages; len(msgs) != 1 || msgs[0].ID != "mid.after-gap" {
			t.Fatalf("%d messages after a snapshot across a gap, want only the new one", len(msgs))
		}
	}
	if !h.m.threads[id].more {
		t.Error("dropped messages can't be loaded again")
	}
}

func TestUnreadOnlyWhenNotOpen(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter")
	open, _ := h.m.chat.Thread()
	h.m.threads[open].Unread = false
	var other core.ThreadID
	for id, st := range h.m.threads {
		if id != open && !st.Unread {
			other = id
		}
	}
	h.do(core.MessageAdded{Message: core.Message{ID: "mid.a", Thread: open, Sender: 101, At: testNow, Text: "a"}})
	h.do(core.MessageAdded{Message: core.Message{ID: "mid.b", Thread: other, Sender: 101, At: testNow, Text: "b"}})
	h.do(core.MessageAdded{Message: core.Message{ID: "mid.c", Thread: other, Sender: h.m.me.ID, At: testNow, Text: "c"}})
	if h.m.threads[open].Unread {
		t.Error("open thread marked unread")
	}
	if !h.m.threads[other].Unread {
		t.Error("other thread not marked unread")
	}
}

func TestNotifyOnlyWhenNotSeen(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter")
	open, _ := h.m.chat.Thread()
	var other, group, muted core.ThreadID
	for id, st := range h.m.threads {
		switch {
		case st.Request:
		case st.Muted:
			muted = id
		case st.IsGroup:
			group = id
		case id != open:
			other = id
		}
	}
	from := h.m.threads[group].Members[0]
	add := func(id core.MessageID, thread core.ThreadID, sender core.UserID, at time.Time) {
		t.Helper()
		h.do(core.MessageAdded{Message: core.Message{ID: id, Thread: thread, Sender: sender, At: at, Text: "hi\x1b[2J"}})
	}
	add("mid.open", open, 101, testNow)
	add("mid.other", other, 101, testNow)
	add("mid.other", other, 101, testNow) // a replay
	add("mid.mine", other, h.m.me.ID, testNow)
	add("mid.old", other, 101, testNow.Add(-2*time.Minute))
	add("mid.group", group, from.ID, testNow)
	add("mid.muted", muted, 101, testNow)
	h.do(tea.BlurMsg{})
	add("mid.blurred", open, 101, testNow)

	o, g := h.m.threads[open].Title, h.m.threads[group].Title
	want := []string{
		h.m.threads[other].Title + ": hi[2J",
		cmp.Or(from.Name, from.Username) + " · " + g + ": hi[2J",
		o + ": hi[2J",
	}
	if !slices.Equal(h.act.notified, want) {
		t.Fatalf("notified %q, want %q", h.act.notified, want)
	}
}

func TestRequests(t *testing.T) {
	h := newHarness(t, 100, 30)
	if s := h.screen(); !strings.Contains(s, "Requests (2)") || strings.Contains(s, "Bento") {
		t.Fatalf("want only a count of the requests in the inbox:\n%s", s)
	}
	first, _ := h.m.list.Selected()
	h.press("R")
	id, _ := h.m.list.Selected()
	if s := h.screen(); !strings.Contains(s, "Message requests (2)") || !strings.Contains(s, "Bento") || !h.m.threads[id].Request {
		t.Fatalf("want the requests after R:\n%s", s)
	}
	h.press("esc")
	if got, _ := h.m.list.Selected(); got != first {
		t.Fatalf("esc went to thread %d, want the inbox's first, %d", got, first)
	}

	// Reading one tells its sender nothing.
	h.press("R", "enter", "r", "e", "E", "d")
	if h.m.focus != paneChat || h.m.reply.ID != "" || h.m.reactTo.ID != "" {
		t.Fatal("a request can be answered before it's accepted")
	}
	h.press("tab", "shift+tab", "shift+tab")
	if h.m.focus == paneComposer {
		t.Fatal("tab reaches the composer in a request")
	}
	h.do(core.ThreadUpdated{Thread: core.Thread{ID: id, Title: "renamed", Unread: true}})
	if !h.m.threads[id].Request {
		t.Fatal("a ThreadUpdated accepted the request")
	}
	h.do(tea.BlurMsg{})
	h.do(core.MessageAdded{Message: core.Message{ID: "mid.more", Thread: id, Sender: core.UserID(id), At: testNow, Text: "hello?"}})
	h.do(tea.FocusMsg{})
	if len(h.act.notified) != 0 || len(h.act.read) != 0 || len(h.act.typing) != 0 {
		t.Fatalf("a request notified %q, was marked read %d times or told of typing %d times", h.act.notified, len(h.act.read), len(h.act.typing))
	}

	h.m.setFocus(paneChat)
	h.act.changeErr = errors.New("accept: boom")
	h.press("a")
	if !h.m.threads[id].Request || len(h.act.read) != 0 || !strings.Contains(h.screen(), "boom") {
		t.Fatalf("a failed accept should change nothing and show the error:\n%s", h.screen())
	}
	h.act.changeErr = nil
	h.press("a")
	if e := h.nextEvent(); e != (core.ThreadRequest{Thread: id}) {
		t.Fatalf("backend got %#v, want the request accepted", e)
	}
	if len(h.act.read) != 1 || h.act.read[0].ID != "mid.more" {
		t.Fatalf("marked read %+v, want the newest message once accepted", h.act.read)
	}
	if got, _ := h.m.list.Selected(); got != id || h.m.requests || !strings.Contains(h.screen(), "Requests (1)") {
		t.Fatalf("the list didn't follow the accepted thread to the inbox:\n%s", h.screen())
	}
	h.press("tab")
	if h.m.focus != paneComposer {
		t.Fatal("tab doesn't reach the composer after accepting")
	}
}

func TestLastRequestAcceptedFromTheList(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("R", "a")
	if !h.m.requests {
		t.Fatal("left the requests while there's one to go")
	}
	id, _ := h.m.list.Selected()
	h.press("a")
	if got, _ := h.m.list.Selected(); h.m.requests || got != id || strings.Contains(h.screen(), "Requests (") {
		t.Fatalf("want the inbox with the accepted thread selected:\n%s", h.screen())
	}
	if len(h.act.read) != 0 {
		t.Fatal("marked a thread read that was never opened")
	}
	h.press("R")
	if h.m.requests {
		t.Fatal("R shows an empty list")
	}
}

// A stranger's new thread can look like a normal one until its folder arrives.
func TestOpenThreadBecomesRequest(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "hi")
	id, _ := h.m.chat.Thread()
	h.do(core.ThreadRequest{Thread: id, Request: true})
	if h.m.focus != paneChat {
		t.Fatal("still in the composer of a request")
	}
	if n := len(h.act.typing); n != 2 || h.act.typing[1].Active {
		t.Fatalf("typing calls %+v, want a start then a stop", h.act.typing)
	}
}

func TestNewDMWithRequester(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.searchFor("theo")
	h.press("enter")
	id, _ := h.m.chat.Thread()
	if got, _ := h.m.list.Selected(); id != 302 || got != id || !h.m.requests || h.m.focus != paneChat {
		t.Fatalf("want the request open, in the requests view:\n%s", h.screen())
	}
}

// listed counts the threads in the list.
func (h *harness) listed() int {
	seen := map[core.ThreadID]bool{}
	h.m.list.Top()
	for {
		id, ok := h.m.list.Selected()
		if !ok || seen[id] {
			h.m.list.Top()
			return len(seen)
		}
		seen[id] = true
		h.press("down")
	}
}

func TestFilter(t *testing.T) {
	h := newHarness(t, 100, 30)
	all := h.listed()
	var group core.Thread
	for _, st := range h.m.threads {
		if st.IsGroup && !st.Request {
			group = st.Thread
		}
	}
	member := group.Members[len(group.Members)-1]
	want := 0
	for _, st := range h.m.threads {
		if !st.Request && slices.ContainsFunc(st.Members, func(u core.User) bool { return u.ID == member.ID }) {
			want++
		}
	}

	// A username finds the groups that person is in too.
	h.press("/", strings.ToUpper(member.Username))
	if got := h.listed(); got != want || want == all {
		t.Fatalf("%q lists %d of %d threads, want %d", member.Username, got, all, want)
	}

	// Letters that are keys elsewhere are text here.
	h.press("?RMamjq")
	if h.m.filter != strings.ToUpper(member.Username)+"?RMamjq" || h.m.help || h.m.requests || h.m.members != 0 {
		t.Fatalf("filter = %q, want every letter typed into it", h.m.filter)
	}
	if h.listed() != 0 || !strings.Contains(h.screen(), "No threads") {
		t.Fatalf("want an empty list:\n%s", h.screen())
	}
	h.press("enter")
	if _, open := h.m.chat.Thread(); open || !h.m.filtering {
		t.Fatal("enter did something with nothing listed")
	}
	h.press("esc")
	if h.m.filtering || h.listed() != all {
		t.Fatal("esc should list every thread again")
	}

	// Backspace takes back a letter, then ends the filter.
	h.press("/", "é", "backspace")
	if h.m.filter != "" || !h.m.filtering {
		t.Fatalf("filter = %q after backspace, want it empty", h.m.filter)
	}
	h.press("backspace")
	if h.m.filtering {
		t.Fatal("backspace on an empty filter should end it")
	}

	// Esc stays on the thread that was found, enter opens it.
	h.press("/")
	h.do(tea.PasteMsg{Content: group.Title})
	id, _ := h.m.list.Selected()
	h.press("esc")
	if got, _ := h.m.list.Selected(); got != id || id != group.ID {
		t.Fatalf("on thread %d after esc, want %d", got, group.ID)
	}
	h.press("/", group.Title, "enter")
	if got, _ := h.m.chat.Thread(); got != group.ID || h.m.filtering {
		t.Fatalf("enter opened thread %d, want %d and no filter", got, group.ID)
	}
}

func TestLongFilterShowsItsEnd(t *testing.T) {
	h := newHarness(t, 60, 15)
	h.press("/", strings.Repeat("x", 40)+"end")
	if s := h.screen(); !strings.Contains(s, "xend█") {
		t.Fatalf("want the end of the filter and the cursor:\n%s", s)
	}
}

func TestHelpFitsASmallTerminal(t *testing.T) {
	h := newHarness(t, 80, 24)
	h.press("?")
	if s := h.screen(); strings.Count(s, "\n") != 23 || !strings.Contains(s, "Esc or ? to close") {
		t.Fatalf("want all of the help in 24 lines:\n%s", s)
	}
}

func TestFilterRequests(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("R", "/", "bento")
	id, ok := h.m.list.Selected()
	if h.listed() != 1 || !ok || !h.m.threads[id].Request {
		t.Fatalf("want only the matching request:\n%s", h.screen())
	}
	h.press("esc")
	if !h.m.requests || h.listed() != 2 {
		t.Fatal("esc should end the filter and stay in the requests")
	}
}

func TestMembers(t *testing.T) {
	h := newHarness(t, 100, 15)
	id, _ := h.m.list.Selected()
	var members []core.User
	for i := range 20 {
		members = append(members, core.User{ID: core.UserID(100 + i), Name: fmt.Sprintf("Member %02d", i), Username: fmt.Sprintf("m%02d", i)})
	}
	h.do(core.ThreadUpdated{Thread: core.Thread{ID: id, Title: "big", IsGroup: true, Members: members}})
	h.press("M")
	if s := h.screen(); !strings.Contains(s, "Members (21)") || !strings.Contains(s, "Member 00 @m00") || strings.Contains(s, "(you)") {
		t.Fatalf("want the first members:\n%s", s)
	}
	h.press(strings.Repeat("j", 40))
	if s := h.screen(); !strings.Contains(s, "(you)") || strings.Contains(s, "Member 00") {
		t.Fatalf("want the end of the list:\n%s", s)
	}
	h.press("k")
	if s := h.screen(); strings.Contains(s, "(you)") {
		t.Fatalf("k should scroll up at once:\n%s", s)
	}
	h.press("esc")
	if h.m.members != 0 || h.m.focus != paneThreads {
		t.Fatal("esc should only close the list")
	}

	// It opens from the messages pane too, at the top.
	h.press("enter", "shift+tab", "M")
	if s := h.screen(); !strings.Contains(s, "Member 00") {
		t.Fatalf("want the open thread's members:\n%s", s)
	}
	h.press("M")
	if h.m.members != 0 {
		t.Fatal("M should close the list")
	}
}

func TestMute(t *testing.T) {
	h := newHarness(t, 100, 30)
	id, _ := h.m.list.Selected()
	h.press("m")
	if !h.m.threads[id].Muted || !strings.Contains(h.screen(), "muted ·") {
		t.Fatalf("not muted after m:\n%s", h.screen())
	}
	if e := h.nextEvent(); e != (core.ThreadMuted{Thread: id, Muted: true}) {
		t.Fatalf("backend got %#v, want a mute", e)
	}
	h.do(core.ThreadUpdated{Thread: core.Thread{ID: id, Title: "renamed"}})
	if !h.m.threads[id].Muted {
		t.Fatal("a ThreadUpdated unmuted the thread")
	}
	h.do(core.ThreadMuted{Thread: id}) // unmuted on another device
	if h.m.threads[id].Muted {
		t.Fatal("still muted after ThreadMuted{Muted: false}")
	}

	h.act.changeErr = errors.New("mute: boom")
	h.press("m")
	if h.m.threads[id].Muted || !strings.Contains(h.screen(), "boom") {
		t.Fatalf("a failed mute should unmute again and show the error:\n%s", h.screen())
	}
}

func TestMarkReadOnlyWhenSeen(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.do(tea.BlurMsg{})
	h.press("enter")
	id, _ := h.m.chat.Thread()
	incoming := func(mid core.MessageID) {
		h.t.Helper()
		h.do(core.MessageAdded{Message: core.Message{ID: mid, Thread: id, Sender: 101, At: testNow, Text: string(mid)}})
	}
	wantRead := func(step string, unread bool, ids ...core.MessageID) {
		t.Helper()
		var got []core.MessageID
		for _, m := range h.act.read {
			got = append(got, m.ID)
		}
		if h.m.threads[id].Unread != unread || !slices.Equal(got, ids) {
			t.Fatalf("%s: unread = %v, MarkRead calls = %v; want %v, %v", step, h.m.threads[id].Unread, got, unread, ids)
		}
	}
	incoming("mid.a")
	wantRead("blurred", true)
	h.do(tea.FocusMsg{})
	wantRead("focused", false, "mid.a")
	incoming("mid.b")
	wantRead("message while focused", false, "mid.a", "mid.b")
	h.press("esc", "?") // ? in the composer is text
	incoming("mid.c")
	wantRead("help open", true, "mid.a", "mid.b")
	h.press("esc")
	wantRead("help closed", false, "mid.a", "mid.b", "mid.c")
	h.do(tea.WindowSizeMsg{Width: 50, Height: 30})
	incoming("mid.d")
	wantRead("too small", true, "mid.a", "mid.b", "mid.c")
}

func TestPgUpAtTopLoadsOlder(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter")
	id, _ := h.m.chat.Thread()
	before := len(h.m.threads[id].Messages)
	h.press("esc", "tab", "g", "pgup")
	if got := len(h.m.threads[id].Messages); got != before+historyPage {
		t.Fatalf("messages = %d, want %d", got, before+historyPage)
	}
}

func TestConnectedReloadsTheOpenThread(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter")
	first, _ := h.m.chat.Thread()
	h.press("esc", "j", "enter")
	if open, _ := h.m.chat.Thread(); open == first {
		t.Fatal("second thread not open")
	}
	loads := h.act.loads
	h.do(core.StatusChanged{Status: core.Connected})
	if h.act.loads != loads+1 {
		t.Fatalf("History calls = %d, want %d", h.act.loads, loads+1)
	}
	if h.m.threads[first].fetched {
		t.Error("first thread not marked stale")
	}
}

func TestConnectedWhileLoadingOlderReloadsAfter(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter")
	id, _ := h.m.chat.Thread()
	st := h.m.threads[id]
	// PgUp's request, still running when the connection comes up.
	older := h.act.History(id, st.Messages[0].ID, historyPage)
	st.loading = true
	loads := h.act.loads
	h.do(core.StatusChanged{Status: core.Connected})
	if h.act.loads != loads {
		t.Fatalf("History calls = %d while loading, want %d", h.act.loads, loads)
	}
	h.run(older)
	if h.act.loads != loads+2 || !st.fetched {
		t.Errorf("History calls = %d, newest page loaded %v; want %d and true", h.act.loads, st.fetched, loads+2)
	}
}

func TestAuthBanner(t *testing.T) {
	cases := map[error]string{
		core.ErrSessionExpired:       "Session expired. Run `meow login`.",
		core.ErrVerificationRequired: "Instagram wants to verify this login.",
		core.ErrConsentRequired:      "Accept Instagram's pending terms",
		core.ErrAccountSuspended:     "This account is suspended.",
	}
	for err, want := range cases {
		h := newHarness(t, 100, 30)
		h.do(core.AuthFailed{Err: fmt.Errorf("restore: %w", err)})
		h.press("j")
		if !strings.Contains(h.screen(), want) {
			t.Errorf("%v: banner missing %q", err, want)
		}
	}
}

func TestErrorClearsOnKey(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.do(ErrorMsg{Err: fmt.Errorf("send: %w", core.ErrRateLimited)})
	if !strings.Contains(h.screen(), "rate-limiting") {
		t.Fatalf("rate-limit message missing:\n%s", h.screen())
	}
	h.press("j")
	if strings.Contains(h.screen(), "rate-limiting") {
		t.Fatal("error still shown after a key")
	}
}

func TestIncomingTextCantInjectEscapes(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter")
	id, _ := h.m.chat.Thread()
	h.do(core.MessageAdded{Message: core.Message{ID: "mid.esc", Thread: id, Sender: 101, At: testNow,
		Text: "a\x1b]0;pwned\x07b\x1b[2Jc\u009bd\te\xff"}})
	got := h.m.threads[id].Messages[len(h.m.threads[id].Messages)-1].Text
	if got != "a]0;pwnedb[2Jcd e\uFFFD" {
		t.Fatalf("text = %q", got)
	}
}

// A quote is a copy of someone's message, so it needs cleaning as well.
func TestQuoteCantInjectEscapes(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter")
	id, _ := h.m.chat.Thread()
	h.do(core.MessageAdded{Message: core.Message{ID: "mid.esc", Thread: id, Sender: 101, At: testNow, Text: "hi",
		ReplyTo: core.Quote{ID: "mid.gone", Text: "a\x1b]0;pwned\x07b\x1b[2J", ContentType: "X\x1b[2J"}}})
	got := h.m.threads[id].Messages[len(h.m.threads[id].Messages)-1].ReplyTo
	if want := (core.Quote{ID: "mid.gone", Text: "a]0;pwnedb[2J", ContentType: "X[2J"}); got != want {
		t.Fatalf("quote = %+v, want %+v", got, want)
	}
}

func TestRunsInProgram(t *testing.T) {
	b := newFake(t)
	tm := teatest.NewTestModel(t, New(&backendActions{b: b}, clock), teatest.WithInitialTermSize(100, 30))
	tm.Send(snapshot(t, b))
	teatest.WaitFor(t, tm.Output(), func(out []byte) bool { return bytes.Contains(out, []byte("COMP2003 project")) },
		teatest.WithDuration(5*time.Second))
	tm.Send(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	tm.WaitFinished(t, teatest.WithFinalTimeout(5*time.Second))
}

// sendOwn sends text in the first thread, applies its echo and selects it.
func (h *harness) sendOwn(text string) core.Message {
	h.t.Helper()
	h.press("enter", text, "enter")
	h.do(h.nextEvent())
	h.press("shift+tab")
	sel, ok := h.m.chat.Selected()
	if !ok || sel.Text != text || sel.State != core.Sent {
		h.t.Fatalf("selected = %+v, want the echo of %q", sel, text)
	}
	return sel
}

func (h *harness) loaded(msg core.Message) core.Message {
	h.t.Helper()
	for _, o := range h.m.threads[msg.Thread].Messages {
		if o.ID == msg.ID {
			return o
		}
	}
	h.t.Fatalf("message %s not loaded", msg.ID)
	return core.Message{}
}

// Instagram edits text, not the caption of a photo or a share.
func TestCantEditLabelledMessage(t *testing.T) {
	h := newHarness(t, 100, 30)
	target := h.sendOwn("look")
	target.Label = "photo"
	h.do(core.MessageAdded{Message: target})
	if sel, _ := h.m.chat.Selected(); sel.Label != "photo" {
		t.Fatalf("selected %+v, want the labelled message", sel)
	}
	h.press("E")
	if h.m.focus == paneComposer || h.m.editing.ID != "" {
		t.Fatalf("E started an edit: focus %d, editing %q", h.m.focus, h.m.editing.ID)
	}
}

func TestEditOwnMessage(t *testing.T) {
	h := newHarness(t, 100, 30)
	target := h.sendOwn("helo")
	h.press("E")
	if h.m.focus != paneComposer || h.m.composer.Value() != "helo" || !strings.Contains(h.screen(), "✎ Editing") {
		t.Fatalf("after E: focus %d, composer %q:\n%s", h.m.focus, h.m.composer.Value(), h.screen())
	}
	h.press("backspace", "backspace", "llo", "enter")
	if got := h.loaded(target); got.Text != "hello" || got.EditedAt.IsZero() {
		t.Fatalf("before the echo: %+v, want the new text, edited", got)
	}
	if h.m.editing.ID != "" || strings.Contains(h.screen(), "Editing") || !strings.Contains(h.screen(), "hello (edited)") {
		t.Fatalf("edit mode not ended, or no (edited):\n%s", h.screen())
	}
	if len(h.openMessages("hello")) != 1 || len(h.act.sent) != 1 {
		t.Fatalf("the edit was sent as a new message: %d sends", len(h.act.sent))
	}
	echo := h.nextEvent().(core.MessageEdited)
	h.do(echo)
	h.do(core.MessageEdited{Thread: echo.Thread, Message: echo.Message, Text: "older", At: echo.At.Add(-time.Minute)})
	if got := h.loaded(target); got.Text != "hello" || !got.EditedAt.Equal(echo.At) {
		t.Fatalf("after the echo and an older edit: %+v", got)
	}
}

func TestEditErrorRestores(t *testing.T) {
	h := newHarness(t, 100, 30)
	target := h.sendOwn("hello")
	h.act.changeErr = errors.New("edit: boom")
	h.press("E", "!", "enter")
	if got := h.loaded(target); got.Text != "hello" || !got.EditedAt.IsZero() {
		t.Fatalf("after a failed edit: %+v, want it unchanged", got)
	}
	if !strings.Contains(h.screen(), "boom") {
		t.Fatalf("error not shown:\n%s", h.screen())
	}
}

func TestEscCancelsEdit(t *testing.T) {
	h := newHarness(t, 100, 30)
	target := h.sendOwn("hello")
	h.press("E", "esc")
	if h.m.editing.ID != "" || h.m.composer.Value() != "" || h.m.focus != paneComposer {
		t.Fatalf("after esc: editing %q, composer %q, focus %d", h.m.editing.ID, h.m.composer.Value(), h.m.focus)
	}
	h.press("new", "enter")
	if got := h.loaded(target); got.Text != "hello" || len(h.act.sent) != 2 {
		t.Fatalf("after esc the next text wasn't a new message: %+v, %d sends", got, len(h.act.sent))
	}
}

func TestUnsendAsksFirst(t *testing.T) {
	h := newHarness(t, 100, 30)
	target := h.sendOwn("oops")
	h.press("d")
	if !strings.Contains(h.screen(), "Unsend this message for everyone? y/n") {
		t.Fatalf("no confirmation:\n%s", h.screen())
	}
	h.press("n")
	if h.loaded(target).Unsent || strings.Contains(h.screen(), "Unsend this") {
		t.Fatalf("n unsent the message or kept asking:\n%s", h.screen())
	}
	h.press("d", "y")
	if got := h.loaded(target); !got.Unsent || got.Text != "" || !strings.Contains(h.screen(), "message unsent") {
		t.Fatalf("after y: %+v\n%s", got, h.screen())
	}
	h.do(h.nextEvent().(core.MessageUnsent))
	h.press("E", "d", "e")
	if h.m.editing.ID != "" || h.m.unsendTo.ID != "" || h.m.reactTo.ID != "" {
		t.Fatalf("an unsent message can still be edited, unsent or reacted to")
	}
}

func TestUnsendErrorRestores(t *testing.T) {
	h := newHarness(t, 100, 30)
	target := h.sendOwn("keep")
	h.act.changeErr = errors.New("unsend: boom")
	h.press("d", "y")
	if got := h.loaded(target); got.Unsent || got.Text != "keep" {
		t.Fatalf("after a failed unsend: %+v", got)
	}
}

func TestOthersMessagesCantBeEditedOrUnsent(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "shift+tab")
	sel, _ := h.m.chat.Selected()
	if sel.Sender == h.m.me.ID {
		t.Fatal("the fake's first thread should end with someone else's message")
	}
	h.press("E", "d")
	if h.m.editing.ID != "" || h.m.unsendTo.ID != "" {
		t.Fatalf("someone else's message: editing %q, unsending %q", h.m.editing.ID, h.m.unsendTo.ID)
	}
	h.do(core.MessageEdited{Thread: sel.Thread, Message: sel.ID, Text: "changed", At: sel.At.Add(time.Minute)})
	if !strings.Contains(h.screen(), "changed (edited)") {
		t.Fatalf("their edit not shown:\n%s", h.screen())
	}
	h.do(core.MessageUnsent{Thread: sel.Thread, Message: sel.ID})
	if got := h.loaded(sel); !got.Unsent || !strings.Contains(h.screen(), "message unsent") {
		t.Fatalf("their unsend not shown: %+v", got)
	}
}

func TestPasteIntoComposer(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter")
	id, _ := h.m.chat.Thread()
	h.do(tea.PasteMsg{Content: "pasted\r\nline two"})
	if got := h.m.composer.Value(); got != "pasted\nline two" {
		t.Fatalf("composer = %q after a paste, want the pasted text", got)
	}
	if want := []core.Typing{{Thread: id, Active: true}}; !slices.Equal(h.act.typing, want) {
		t.Fatalf("typing calls %+v after a paste, want %+v", h.act.typing, want)
	}
	h.press("enter")
	h.wantOne("pasted\nline two", core.Sending)
}

func TestPasteOutsideComposerIgnored(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("enter", "shift+tab")
	h.do(tea.PasteMsg{Content: "nope"})
	if got := h.m.composer.Value(); got != "" {
		t.Fatalf("composer = %q after a paste in the messages pane, want empty", got)
	}
}

// searchFor opens the new message box and searches for query.
func (h *harness) searchFor(query string) {
	h.t.Helper()
	h.press("ctrl+n", query)
	h.expire() // the search runs once typing pauses
}

func TestNewDMSearchesOncePerPause(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("ctrl+n", "pri")
	if len(h.act.searches) != 0 {
		t.Fatalf("searched while typing: %q", h.act.searches)
	}
	h.expire()
	if !slices.Equal(h.act.searches, []string{"pri"}) {
		t.Fatalf("searches = %q, want one for the whole query", h.act.searches)
	}
	if s := h.screen(); !strings.Contains(s, "Priya Sharma @priya.sharma") || !strings.Contains(s, "Priya S. @priya.s.art") {
		t.Fatalf("results missing:\n%s", s)
	}

	// Clearing the query doesn't search.
	h.press("backspace", "backspace", "backspace")
	h.expire()
	if len(h.act.searches) != 1 {
		t.Errorf("searches = %q", h.act.searches)
	}
	if !strings.Contains(h.screen(), "type a name or username") {
		t.Errorf("no prompt for an empty query:\n%s", h.screen())
	}
}

func TestNewDMIgnoresStaleResults(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("ctrl+n", "pri")
	h.press("x") // before the search for "pri" answers
	h.do(SearchMsg{Query: "pri", Users: []core.User{{ID: 101, Username: "priya.sharma", Name: "Priya Sharma"}}})
	if s := h.screen(); strings.Contains(s, "@priya.sharma") || !strings.Contains(s, "searching…") {
		t.Fatalf("stale results shown:\n%s", s)
	}
	h.press("enter") // nothing to pick yet
	if !h.m.newDM {
		t.Fatal("box closed with nothing picked")
	}
	h.expire()
	if !strings.Contains(h.screen(), "no one found") {
		t.Errorf("no empty result:\n%s", h.screen())
	}
}

func TestNewDMOpensAnExistingThread(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.searchFor("priya")
	h.press("enter")
	if h.m.newDM {
		t.Fatal("box still open")
	}
	id, ok := h.m.chat.Thread()
	if !ok || id != 101 || h.m.focus != paneComposer {
		t.Fatalf("open thread %d (%v), focus %d", id, ok, h.m.focus)
	}
	if sel, _ := h.m.list.Selected(); sel != 101 {
		t.Errorf("list cursor on %d", sel)
	}
	if len(h.m.threads[101].Messages) == 0 {
		t.Error("no messages")
	}
}

func TestNewDMWithSomeoneNew(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.searchFor("olivia")
	h.press("enter")
	id, ok := h.m.chat.Thread()
	if !ok || id != 201 || h.m.focus != paneComposer {
		t.Fatalf("open thread %d (%v), focus %d", id, ok, h.m.focus)
	}
	if s := h.screen(); !strings.Contains(s, "Olivia") {
		t.Fatalf("new DM not shown:\n%s", s)
	}

	h.press("hi there", "enter")
	h.wantOne("hi there", core.Sending)
	h.do(h.nextEvent()) // the new thread
	h.do(h.nextEvent()) // the echo
	h.wantOne("hi there", core.Sent)
	if st := h.m.threads[201]; st.LastActivity.IsZero() {
		t.Error("thread has no activity after its first message")
	}
	if sel, _ := h.m.list.Selected(); sel != 201 {
		t.Errorf("list cursor on %d", sel)
	}
}

func TestNewDMKeys(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.press("ctrl+n", "?") // typed, not help
	if h.m.help || h.m.search.Query() != "?" {
		t.Fatalf("help %v, query %q", h.m.help, h.m.search.Query())
	}
	h.press("esc")
	if h.m.newDM {
		t.Fatal("Esc didn't close the box")
	}
	h.press("?", "ctrl+n") // no box over the help
	if h.m.newDM {
		t.Error("box opened over the help")
	}
	h.press("esc", "ctrl+n")
	h.do(tea.PasteMsg{Content: "pri\nya"})
	if h.m.search.Query() != "pri ya" {
		t.Errorf("pasted query = %q", h.m.search.Query())
	}
}

func TestNewDMErrors(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.act.searchErr = fmt.Errorf("search: %w", core.ErrRateLimited)
	h.searchFor("pri")
	if !strings.Contains(h.screen(), "rate-limiting") {
		t.Errorf("search error not shown:\n%s", h.screen())
	}

	h.act.searchErr = nil
	h.act.startErr = errors.New("open chat: fake failure")
	h.press("esc")
	h.searchFor("olivia")
	before, _ := h.m.chat.Thread()
	h.press("enter")
	if after, _ := h.m.chat.Thread(); after != before || !strings.Contains(h.screen(), "fake failure") {
		t.Errorf("open thread %d → %d, screen:\n%s", before, after, h.screen())
	}
}
