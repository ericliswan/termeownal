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

package fake

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"termeownal/internal/core"
)

var fixedNow = time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)

// newBackend returns a logged-in Backend that is closed when the test ends.
func newBackend(t *testing.T, opts Options) *Backend {
	t.Helper()
	if opts.Now == nil {
		opts.Now = func() time.Time { return fixedNow }
	}
	b := New(opts)
	t.Cleanup(b.Close)
	if err := b.Restore(t.Context(), core.Session{Auth: login(t, "tester"), SeqID: 500}); err != nil {
		t.Fatal(err)
	}
	return b
}

func login(t *testing.T, user string) core.AuthData {
	t.Helper()
	var a Authenticator
	if _, err := a.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	step, err := a.Submit(t.Context(), map[string]string{"username": user, "password": "pw"})
	if err != nil || step.Result == nil {
		t.Fatalf("Submit = %+v, %v", step, err)
	}
	return step.Result.Auth
}

// next returns the next event or fails after a timeout.
func next(t *testing.T, b *Backend) core.Event {
	t.Helper()
	select {
	case ev := <-b.Events():
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
		return nil
	}
}

func TestLogin(t *testing.T) {
	var a Authenticator
	step, err := a.Start(t.Context())
	if err != nil || len(step.Fields) != 2 || !step.Fields[1].Secret {
		t.Fatalf("Start = %+v, %v", step, err)
	}
	for _, vals := range []map[string]string{
		{"username": "x", "password": WrongPassword},
		{"username": "x"},
		{"password": "pw"},
	} {
		if _, err := a.Submit(t.Context(), vals); err == nil {
			t.Errorf("Submit(%v) succeeded", vals)
		}
	}
	step, err = a.Submit(t.Context(), map[string]string{"username": "x", "password": "hunter2"})
	if err != nil || step.Result == nil || step.Result.Me != me {
		t.Fatalf("Submit = %+v, %v", step, err)
	}
	if strings.Contains(string(step.Result.Auth), "hunter2") {
		t.Error("auth data contains the password")
	}
}

func TestNeedsRestore(t *testing.T) {
	b := New(Options{})
	defer b.Close()
	if _, _, err := b.Snapshot(t.Context()); !errors.Is(err, core.ErrSessionExpired) {
		t.Errorf("Snapshot before Restore: %v", err)
	}
	if err := b.Connect(t.Context()); !errors.Is(err, core.ErrSessionExpired) {
		t.Errorf("Connect before Restore: %v", err)
	}
	if err := b.Restore(t.Context(), core.Session{Auth: core.AuthData("junk")}); !errors.Is(err, core.ErrSessionExpired) {
		t.Errorf("Restore(junk): %v", err)
	}
	auth := login(t, "tester")
	if err := b.Restore(t.Context(), core.Session{Auth: auth}); err != nil {
		t.Fatal(err)
	}
	if got, err := b.ExportAuth(); err != nil || string(got) != string(auth) {
		t.Errorf("ExportAuth = %q, %v", got, err)
	}
	b.Close()
	if got, err := b.ExportAuth(); err != nil || string(got) != string(auth) {
		t.Errorf("ExportAuth after Close = %q, %v", got, err)
	}
}

func TestSnapshot(t *testing.T) {
	b := newBackend(t, Options{})
	gotMe, threads, err := b.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if gotMe != me || len(threads) != len(threadSpecs)+len(requesters) {
		t.Fatalf("me = %+v, %d threads", gotMe, len(threads))
	}
	var groups, unread, replies int
	for i, th := range threads {
		if i > 0 && th.LastActivity.After(threads[i-1].LastActivity) {
			t.Errorf("thread %d is newer than the one before it", i)
		}
		if th.Title == "" || len(th.Members) == 0 || len(th.Messages) == 0 {
			t.Errorf("thread %d incomplete: %+v", th.ID, th)
		}
		if th.IsGroup {
			groups++
		} else if th.ID != core.ThreadID(th.Members[0].ID) {
			t.Errorf("1:1 thread %d is not keyed by the other user", th.ID)
		}
		if th.Unread {
			unread++
			if last := th.Messages[len(th.Messages)-1]; last.Sender == me.ID {
				t.Errorf("unread thread %d ends with my own message", th.ID)
			}
		}
		for _, m := range th.Messages {
			if m.Thread != th.ID {
				t.Errorf("message %s has thread %d, want %d", m.ID, m.Thread, th.ID)
			}
			if m.ReplyTo.ID != "" {
				replies++
			}
		}
		if len(th.ReadUpTo) != len(th.Members) {
			t.Errorf("thread %d: read positions %v for %d members", th.ID, th.ReadUpTo, len(th.Members))
		}
	}
	if groups == 0 || unread == 0 || replies == 0 {
		t.Errorf("%d groups, %d unread, %d replies; want some of each", groups, unread, replies)
	}

	_, again, _ := newBackend(t, Options{}).Snapshot(t.Context())
	if !reflect.DeepEqual(threads, again) {
		t.Error("the same clock gave different data")
	}
}

func TestHistoryPaging(t *testing.T) {
	b := newBackend(t, Options{})
	_, threads, _ := b.Snapshot(t.Context())
	for _, th := range threads {
		var all []core.Message
		var before core.MessageID
		for more := true; more; {
			page, m, err := b.History(t.Context(), th.ID, before, 50)
			if err != nil {
				t.Fatal(err)
			}
			if len(page) == 0 {
				t.Fatalf("thread %d: empty page with more", th.ID)
			}
			all = append(page, all...)
			before, more = page[0].ID, m
		}
		seen := map[core.MessageID]bool{}
		for i, m := range all {
			if seen[m.ID] {
				t.Fatalf("thread %d: duplicate %s", th.ID, m.ID)
			}
			seen[m.ID] = true
			if i > 0 && m.At.Before(all[i-1].At) {
				t.Fatalf("thread %d: history out of order at %d", th.ID, i)
			}
		}
		if want := th.Messages[len(th.Messages)-1].ID; all[len(all)-1].ID != want {
			t.Errorf("thread %d: newest history %s, snapshot %s", th.ID, all[len(all)-1].ID, want)
		}
	}
	if _, _, err := b.History(t.Context(), threads[0].ID, "mid.nope", 10); err == nil {
		t.Error("unknown before ID accepted")
	}
}

func TestSendEchoesOnce(t *testing.T) {
	b := newBackend(t, Options{})
	_, threads, _ := b.Snapshot(t.Context())
	th := threads[0].ID
	otid := b.NewOTID()
	if otid == b.NewOTID() {
		t.Fatal("NewOTID repeated")
	}
	for range 3 { // retries with the same OTID
		if err := b.Send(t.Context(), th, "hello", otid, ""); err != nil {
			t.Fatal(err)
		}
	}
	added, ok := next(t, b).(core.MessageAdded)
	if !ok || added.Message.OTID != otid || added.Message.Sender != me.ID ||
		added.Message.Text != "hello" || added.Message.State != core.Sent {
		t.Fatalf("echo = %+v", added)
	}
	if seq, ok := next(t, b).(core.SeqAdvanced); !ok || seq.SeqID != 501 {
		t.Fatalf("after echo: %+v", seq)
	}
	select {
	case ev := <-b.Events():
		t.Fatalf("second echo: %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
	page, _, _ := b.History(t.Context(), th, "", 1)
	if page[0].ID != added.Message.ID {
		t.Error("sent message missing from history")
	}
	if err := b.Send(t.Context(), 12345, "hi", b.NewOTID(), ""); err == nil {
		t.Error("send to unknown thread succeeded")
	}
}

func TestSearchUsers(t *testing.T) {
	b := newBackend(t, Options{})
	for _, tc := range []struct {
		query string
		want  []core.UserID
	}{
		{query: "priya", want: []core.UserID{101, 203}},
		{query: " PRIYA ", want: []core.UserID{101, 203}},
		{query: "olivia", want: []core.UserID{201}},
		{query: "ゆき", want: []core.UserID{110}},
		{query: "a", want: []core.UserID{101, 102, 103, 105, 106, 108, 109, 111, 112, 201}}, // at most 10
		{query: "nobody"},
		{query: " "},
	} {
		got, err := b.SearchUsers(t.Context(), tc.query)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]core.UserID, len(got))
		for i, u := range got {
			ids[i] = u.ID
		}
		if !slices.Equal(ids, tc.want) {
			t.Errorf("%q: found %v, want %v", tc.query, ids, tc.want)
		}
	}
}

func TestStartDMWithAnExistingThread(t *testing.T) {
	b := newBackend(t, Options{})
	_, threads, _ := b.Snapshot(t.Context())
	got, err := b.StartDM(t.Context(), people[0])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, threads[0]) {
		t.Errorf("thread:\n got %+v\nwant %+v", got, threads[0])
	}
}

func TestStartDMWithSomeoneNew(t *testing.T) {
	b := newBackend(t, Options{})
	olivia := strangers[0]
	th, err := b.StartDM(t.Context(), olivia)
	if err != nil {
		t.Fatal(err)
	}
	want := core.Thread{ID: core.ThreadID(olivia.ID), Title: "Olivia", Members: []core.User{olivia}}
	if !reflect.DeepEqual(th, want) {
		t.Fatalf("thread = %+v, want %+v", th, want)
	}
	if _, threads, _ := b.Snapshot(t.Context()); slices.ContainsFunc(threads, func(t core.Thread) bool { return t.ID == th.ID }) {
		t.Fatal("new DM exists before its first message")
	}
	if msgs, more, err := b.History(t.Context(), th.ID, "", 20); err != nil || msgs != nil || more {
		t.Fatalf("history: %v, %v, %v", msgs, more, err)
	}

	otid := b.NewOTID()
	for range 2 { // a retry
		if err := b.Send(t.Context(), th.ID, "hi", otid, ""); err != nil {
			t.Fatal(err)
		}
	}
	updated, ok := next(t, b).(core.ThreadUpdated)
	if !ok || updated.Thread.ID != th.ID || updated.Thread.Title != "Olivia" || len(updated.Thread.Messages) != 1 {
		t.Fatalf("before echo: %+v", updated)
	}
	if added, ok := next(t, b).(core.MessageAdded); !ok || added.Message.OTID != otid || added.Message.Thread != th.ID {
		t.Fatalf("echo = %+v", added)
	}
	if _, ok := next(t, b).(core.SeqAdvanced); !ok {
		t.Fatal("no SeqAdvanced after the echo")
	}
	if _, threads, _ := b.Snapshot(t.Context()); threads[0].ID != th.ID {
		t.Errorf("newest thread is %d, want the new DM", threads[0].ID)
	}

	if _, err := b.StartDM(t.Context(), core.User{ID: 999, Name: "Nobody"}); err == nil {
		t.Error("DM with an unknown user started")
	}
}

// After a restart, a new DM's cached thread with a failed first message
// works without StartDM, as with Instagram.
func TestNewDMAfterRestart(t *testing.T) {
	b := newBackend(t, Options{})
	id := core.ThreadID(strangers[1].ID)
	if msgs, more, err := b.History(t.Context(), id, "", 20); err != nil || msgs != nil || more {
		t.Fatalf("history: %v, %v, %v", msgs, more, err)
	}
	if err := b.Send(t.Context(), id, "hi", b.NewOTID(), ""); err != nil {
		t.Fatal(err)
	}
	if updated, ok := next(t, b).(core.ThreadUpdated); !ok || updated.Thread.ID != id || updated.Thread.Title != "Sam" {
		t.Fatalf("before echo: %+v", updated)
	}
	if added, ok := next(t, b).(core.MessageAdded); !ok || added.Message.Thread != id {
		t.Fatalf("echo = %+v", added)
	}

	if _, _, err := b.History(t.Context(), 999, "", 20); err == nil {
		t.Error("history of a thread with no one")
	}
	if err := b.Send(t.Context(), 999, "hi", b.NewOTID(), ""); err == nil {
		t.Error("sent to a thread with no one")
	}
}

func TestSendReply(t *testing.T) {
	b := newBackend(t, Options{})
	_, threads, _ := b.Snapshot(t.Context())
	th := threads[0]
	to := th.Messages[len(th.Messages)-1]
	if err := b.Send(t.Context(), th.ID, "re", b.NewOTID(), to.ID); err != nil {
		t.Fatal(err)
	}
	added := next(t, b).(core.MessageAdded)
	want := core.Quote{ID: to.ID, Sender: to.Sender, Text: to.Text, ContentType: to.ContentType}
	if added.Message.ReplyTo != want {
		t.Errorf("echo replies to %+v, want %+v", added.Message.ReplyTo, want)
	}
	if err := b.Send(t.Context(), th.ID, "re", b.NewOTID(), "mid.nope"); err == nil {
		t.Error("reply to an unknown message accepted")
	}
}

func TestReact(t *testing.T) {
	b := newBackend(t, Options{})
	_, threads, _ := b.Snapshot(t.Context())
	th := threads[0]
	seeded := false
	for _, m := range th.Messages {
		seeded = seeded || len(m.Reactions) > 0
	}
	if !seeded {
		t.Error("no canned reactions in the newest messages")
	}
	msg := th.Messages[len(th.Messages)-1]
	ownReaction := func() string {
		t.Helper()
		page, _, _ := b.History(t.Context(), th.ID, "", 1)
		for _, r := range page[0].Reactions {
			if r.User == me.ID {
				return r.Emoji
			}
		}
		return ""
	}

	for _, emoji := range []string{"❤️", "😂"} {
		if err := b.React(t.Context(), th.ID, msg.ID, emoji, false); err != nil {
			t.Fatal(err)
		}
		added, ok := next(t, b).(core.ReactionAdded)
		if !ok || added.Message != msg.ID || added.Reaction.User != me.ID || added.Reaction.Emoji != emoji || added.Reaction.ID == "" {
			t.Fatalf("echo = %+v", added)
		}
		if _, ok := next(t, b).(core.SeqAdvanced); !ok {
			t.Fatal("no SeqAdvanced after the echo")
		}
		if got := ownReaction(); got != emoji {
			t.Fatalf("own reaction = %q, want %q", got, emoji)
		}
	}
	if !reflect.DeepEqual(th.Messages[len(th.Messages)-1], msg) {
		t.Error("React changed a message Snapshot returned")
	}

	if err := b.React(t.Context(), th.ID, msg.ID, "😂", true); err != nil {
		t.Fatal(err)
	}
	if removed, ok := next(t, b).(core.ReactionRemoved); !ok || removed != (core.ReactionRemoved{Thread: th.ID, Message: msg.ID, User: me.ID}) {
		t.Fatalf("echo = %+v", removed)
	}
	next(t, b)
	if got := ownReaction(); got != "" {
		t.Fatalf("own reaction %q after removal", got)
	}
	if err := b.React(t.Context(), th.ID, "mid.nope", "❤️", false); err == nil {
		t.Error("reaction to an unknown message accepted")
	}
}

func TestEditAndUnsend(t *testing.T) {
	b := newBackend(t, Options{})
	_, threads, _ := b.Snapshot(t.Context())
	th := threads[0]
	i := slices.IndexFunc(th.Messages, func(m core.Message) bool { return m.Sender == me.ID })
	j := slices.IndexFunc(th.Messages, func(m core.Message) bool { return m.Sender != me.ID })
	if i < 0 || j < 0 {
		t.Fatal("the first thread needs a message from each side")
	}
	own, theirs := th.Messages[i], th.Messages[j]
	cached := func() core.Message {
		t.Helper()
		page, _, _ := b.History(t.Context(), th.ID, "", len(th.Messages))
		return page[slices.IndexFunc(page, func(m core.Message) bool { return m.ID == own.ID })]
	}

	if err := b.Edit(t.Context(), th.ID, own.ID, "edited"); err != nil {
		t.Fatal(err)
	}
	edited, ok := next(t, b).(core.MessageEdited)
	if !ok || edited.Thread != th.ID || edited.Message != own.ID || edited.Text != "edited" || edited.At.IsZero() {
		t.Fatalf("echo = %+v", edited)
	}
	next(t, b)
	if m := cached(); m.Text != "edited" || !m.EditedAt.Equal(edited.At) {
		t.Fatalf("after the edit: %+v", m)
	}
	if !reflect.DeepEqual(th.Messages[i], own) {
		t.Error("Edit changed a message Snapshot returned")
	}

	if err := b.Unsend(t.Context(), th.ID, own.ID); err != nil {
		t.Fatal(err)
	}
	if unsent, ok := next(t, b).(core.MessageUnsent); !ok || unsent != (core.MessageUnsent{Thread: th.ID, Message: own.ID}) {
		t.Fatalf("echo = %+v", unsent)
	}
	next(t, b)
	if m := cached(); !m.Unsent || m.Text != "" || m.Reactions != nil {
		t.Fatalf("after the unsend: %+v", m)
	}

	for name, err := range map[string]error{
		"edit someone else's":   b.Edit(t.Context(), th.ID, theirs.ID, "x"),
		"unsend someone else's": b.Unsend(t.Context(), th.ID, theirs.ID),
		"edit an unsent one":    b.Edit(t.Context(), th.ID, own.ID, "x"),
		"edit to nothing":       b.Edit(t.Context(), th.ID, own.ID, ""),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAcceptRequest(t *testing.T) {
	b := newBackend(t, Options{})
	_, threads, _ := b.Snapshot(t.Context())
	th := threads[0]
	if err := b.AcceptRequest(t.Context(), th.ID); err != nil {
		t.Fatal(err)
	}
	if ev := next(t, b); ev != (core.ThreadRequest{Thread: th.ID}) {
		t.Fatalf("echo = %+v", ev)
	}
	if err := b.AcceptRequest(t.Context(), 1); err == nil {
		t.Error("accepted an unknown thread")
	}
}

func TestMute(t *testing.T) {
	b := newBackend(t, Options{})
	_, threads, _ := b.Snapshot(t.Context())
	if !slices.ContainsFunc(threads, func(th core.Thread) bool { return th.Muted }) {
		t.Error("no seeded thread is muted")
	}
	th := threads[0]
	if err := b.Mute(t.Context(), th.ID, !th.Muted); err != nil {
		t.Fatal(err)
	}
	if ev := next(t, b); ev != (core.ThreadMuted{Thread: th.ID, Muted: !th.Muted}) {
		t.Fatalf("echo = %+v", ev)
	}
	_, threads, _ = b.Snapshot(t.Context())
	if i := slices.IndexFunc(threads, func(x core.Thread) bool { return x.ID == th.ID }); threads[i].Muted == th.Muted {
		t.Error("Snapshot doesn't show the change")
	}
	if err := b.Mute(t.Context(), 1, true); err == nil {
		t.Error("muted an unknown thread")
	}
}

func TestReadAfter(t *testing.T) {
	b := newBackend(t, Options{ReadAfter: time.Millisecond})
	_, threads, _ := b.Snapshot(t.Context())
	th := threads[0]
	if err := b.Send(t.Context(), th.ID, "hello", b.NewOTID(), ""); err != nil {
		t.Fatal(err)
	}
	echo := next(t, b).(core.MessageAdded).Message
	next(t, b) // its SeqAdvanced
	want := core.ReadReceipt{Thread: th.ID, User: th.Members[0].ID, UpTo: echo.At}
	if got := next(t, b); got != want {
		t.Fatalf("after the echo: %+v, want %+v", got, want)
	}
	if seq, ok := next(t, b).(core.SeqAdvanced); !ok || seq.SeqID != 502 {
		t.Fatalf("after the receipt: %+v", seq)
	}
	_, threads, _ = b.Snapshot(t.Context())
	if got := threads[0].ReadUpTo[want.User]; !got.Equal(echo.At) {
		t.Errorf("snapshot has %v read up to %v, want %v", want.User, got, echo.At)
	}
}

func TestTypingBeforeIncoming(t *testing.T) {
	b := newBackend(t, Options{IncomingEvery: time.Millisecond, TypingFor: time.Millisecond})
	_, threads, _ := b.Snapshot(t.Context())
	if err := b.Typing(t.Context(), threads[0].ID, true); err != nil {
		t.Fatal(err)
	}
	if err := b.Typing(t.Context(), 42, true); err == nil {
		t.Error("typing in an unknown thread accepted")
	}
	go func() { _ = b.Connect(t.Context()) }()
	next(t, b) // Connected
	typing, ok := next(t, b).(core.Typing)
	if !ok || !typing.Active {
		t.Fatalf("first event %+v, want a start of typing", typing)
	}
	m := next(t, b).(core.MessageAdded).Message
	if m.Thread != typing.Thread || m.Sender != typing.User {
		t.Fatalf("message %+v doesn't follow typing %+v", m, typing)
	}
}

func TestSeqIDsFollowTheirDeltas(t *testing.T) {
	b := newBackend(t, Options{IncomingEvery: time.Millisecond})
	_, threads, _ := b.Snapshot(t.Context())
	go func() { _ = b.Connect(t.Context()) }()

	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() { _ = b.Send(t.Context(), threads[i%len(threads)].ID, "hi", b.NewOTID(), "") })
	}
	wg.Wait()

	var seq int64 = 500
	pending := false // a MessageAdded is waiting for its SeqAdvanced
	for seq < 560 {
		switch ev := next(t, b).(type) {
		case core.MessageAdded:
			if pending {
				t.Fatal("two deltas without a SeqAdvanced between")
			}
			pending = true
		case core.SeqAdvanced:
			if !pending || ev.SeqID != seq+1 {
				t.Fatalf("SeqAdvanced %d after %d, pending=%v", ev.SeqID, seq, pending)
			}
			seq, pending = ev.SeqID, false
		}
	}
}

func TestIncomingAndMarkRead(t *testing.T) {
	b := newBackend(t, Options{IncomingEvery: time.Millisecond})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- b.Connect(ctx) }()

	if ev := next(t, b); ev != (core.StatusChanged{Status: core.Connected}) {
		t.Fatalf("first event %+v", ev)
	}
	added, ok := next(t, b).(core.MessageAdded)
	if !ok || added.Message.Sender == me.ID || added.Message.Text == "" {
		t.Fatalf("incoming = %+v", added)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Connect = %v", err)
	}

	unread := func() bool {
		_, threads, _ := b.Snapshot(t.Context())
		for _, th := range threads {
			if th.ID == added.Message.Thread {
				return th.Unread
			}
		}
		t.Fatal("thread gone")
		return false
	}
	if !unread() {
		t.Error("incoming message didn't mark the thread unread")
	}
	if err := b.MarkRead(t.Context(), added.Message); err != nil {
		t.Fatal(err)
	}
	if unread() {
		t.Error("MarkRead didn't clear unread")
	}
}

// Close must not panic or hang while events are blocked on a full queue.
func TestCloseWhileBlocked(t *testing.T) {
	b := New(Options{IncomingEvery: time.Microsecond, EchoDelay: time.Microsecond})
	if err := b.Restore(t.Context(), core.Session{Auth: login(t, "tester")}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error)
	go func() { done <- b.Connect(t.Context()) }()
	_, threads, _ := b.Snapshot(t.Context())
	for range queueSize {
		_ = b.Send(t.Context(), threads[0].ID, "hi", b.NewOTID(), "")
	}
	time.Sleep(20 * time.Millisecond) // let the queue fill

	b.Close()
	b.Close()
	if err := <-done; err != nil {
		t.Errorf("Connect after Close = %v", err)
	}
	n := 0
	for range b.Events() {
		n++
	}
	if n != queueSize {
		t.Errorf("drained %d events, want a full queue of %d", n, queueSize)
	}
	if err := b.Send(t.Context(), threads[0].ID, "hi", b.NewOTID(), ""); !errors.Is(err, errClosed) {
		t.Errorf("Send after Close = %v", err)
	}
}
