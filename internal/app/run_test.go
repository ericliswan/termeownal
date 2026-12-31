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

package app

import (
	"context"
	"slices"
	"testing"

	"termeownal/internal/core"
	"termeownal/internal/ui"
)

func ids(msgs []core.Message) []core.MessageID {
	out := make([]core.MessageID, len(msgs))
	for i, m := range msgs {
		out[i] = m.ID
	}
	return out
}

// TestHistory pages back through a thread as the UI does, then again with
// the backend gone: every page but the newest comes from the cache.
func TestHistory(t *testing.T) {
	b := restoredFake(t)
	st := openStore(t)
	ctx := context.Background()
	me, threads, err := b.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMe(ctx, me); err != nil {
		t.Fatal(err)
	}
	if err := st.PutThreads(ctx, threads); err != nil {
		t.Fatal(err)
	}
	a := actions{ctx: ctx, b: b, st: st}

	// The snapshot caches each thread's newest 20 of 180 messages. Pages of
	// 14 are then part cached, part fetched, and the last is short, so
	// offline it can only come from the cache.
	const n = 14
	type page struct {
		before core.MessageID
		ids    []core.MessageID
		more   bool
	}
	var pages []page
	for before := core.MessageID(""); ; {
		msgs, more, err := a.history(101, before, n)
		if err != nil {
			t.Fatal(err)
		}
		want, wantMore, err := b.History(ctx, 101, before, n)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(ids(msgs), ids(want)) || more != wantMore {
			t.Fatalf("page before %q: got %v (more %v), want %v (more %v)", before, ids(msgs), more, ids(want), wantMore)
		}
		pages = append(pages, page{before, ids(msgs), more})
		if !more {
			break
		}
		before = msgs[0].ID
	}

	b.Close()
	if _, _, err := a.history(101, "", n); err == nil {
		t.Error("loaded the newest page without the backend")
	}
	for _, p := range pages[1:] {
		msgs, more, err := a.history(101, p.before, n)
		if err != nil || !slices.Equal(ids(msgs), p.ids) || more != p.more {
			t.Errorf("offline page before %q: got %v (more %v, err %v), want %v (more %v)", p.before, ids(msgs), more, err, p.ids, p.more)
		}
	}
}

// TestFailedSendSurvivesRestart sends with the backend gone: the local copy
// is cached first, so the next start shows it as failed, ready to retry.
func TestFailedSendSurvivesRestart(t *testing.T) {
	b := restoredFake(t)
	st := openStore(t)
	ctx := context.Background()
	_, threads, err := b.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutThreads(ctx, threads); err != nil {
		t.Fatal(err)
	}
	b.Close()
	local := core.Message{ID: "local:otid-1", Thread: 101, Sender: 1, At: testNow, Text: "hi", OTID: "otid-1", State: core.Sending}
	sent, ok := actions{ctx: ctx, b: b, st: st, newDMs: new(newDMs)}.Send(local)().(ui.SentMsg)
	if !ok || sent.Err == nil {
		t.Fatalf("Send with the backend closed = %+v, want an error", sent)
	}

	if err := st.FailUnsent(ctx); err != nil { // as the next start does
		t.Fatal(err)
	}
	msgs, _, err := st.History(ctx, 101, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(msgs, func(m core.Message) bool { return m.ID == local.ID })
	if i < 0 || msgs[i].State != core.SendFailed || msgs[i].OTID != local.OTID {
		t.Fatalf("cached messages = %+v, want %s failed", msgs, local.ID)
	}
}

// A new DM's thread is cached with its first message, so if that fails the
// next start still lists the thread, and the message can be retried.
func TestNewDMSurvivesRestart(t *testing.T) {
	b := restoredFake(t)
	st := openStore(t)
	ctx := context.Background()
	a := actions{ctx: ctx, b: b, st: st, newDMs: new(newDMs)}
	olivia := core.User{ID: 201, Username: "olivia.green", Name: "Olivia Green"}
	started, ok := a.StartDM(olivia)().(ui.DMStartedMsg)
	if !ok || started.Err != nil {
		t.Fatalf("StartDM = %+v", started)
	}
	b.Close()
	local := core.Message{ID: "local:otid-1", Thread: started.Thread.ID, Sender: 1, At: testNow, Text: "hi", OTID: "otid-1", State: core.Sending}
	if sent, ok := a.Send(local)().(ui.SentMsg); !ok || sent.Err == nil {
		t.Fatalf("Send with the backend closed = %+v, want an error", sent)
	}

	if err := st.FailUnsent(ctx); err != nil { // as the next start does
		t.Fatal(err)
	}
	_, cached, err := st.Snapshot(ctx, snapshotMessages)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(cached, func(t core.Thread) bool { return t.ID == started.Thread.ID })
	if i < 0 {
		t.Fatalf("thread %d not cached", started.Thread.ID)
	}
	if th := cached[i]; th.Title != started.Thread.Title || len(th.Messages) != 1 || th.Messages[0].State != core.SendFailed {
		t.Fatalf("cached thread = %+v, want %q with the failed message", th, started.Thread.Title)
	}

	// The next start's backend has never heard of the new DM.
	a = actions{ctx: ctx, b: restoredFake(t), st: st, newDMs: new(newDMs)}
	hist, ok := a.History(started.Thread.ID, "", 50)().(ui.HistoryMsg)
	if !ok || hist.Err != nil || !slices.Equal(ids(hist.Messages), []core.MessageID{local.ID}) {
		t.Fatalf("History = %+v, want the failed message", hist)
	}
	if sent, ok := a.Send(hist.Messages[0])().(ui.SentMsg); !ok || sent.Err != nil {
		t.Fatalf("retry = %+v", sent)
	}
}

func TestMarkReadClearsCachedUnread(t *testing.T) {
	b := restoredFake(t)
	st := openStore(t)
	ctx := context.Background()
	_, threads, err := b.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutThreads(ctx, threads); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(threads, func(t core.Thread) bool { return t.Unread && len(t.Messages) > 0 })
	if i < 0 {
		t.Fatal("fake has no unread thread with messages")
	}
	upTo := threads[i].Messages[len(threads[i].Messages)-1]
	if msg := (actions{ctx: ctx, b: b, st: st}).MarkRead(upTo)(); msg != nil {
		t.Fatalf("MarkRead = %+v, want nil", msg)
	}
	_, cached, err := st.Snapshot(ctx, snapshotMessages)
	if err != nil {
		t.Fatal(err)
	}
	if j := slices.IndexFunc(cached, func(t core.Thread) bool { return t.ID == upTo.Thread }); j < 0 || cached[j].Unread {
		t.Fatalf("cached thread %d still unread", upTo.Thread)
	}
}

func TestAcceptRequestUpdatesTheCache(t *testing.T) {
	b := restoredFake(t)
	st := openStore(t)
	ctx := context.Background()
	_, threads, err := b.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	th := threads[0]
	th.Request = true
	if err := st.PutThreads(ctx, []core.Thread{th}); err != nil {
		t.Fatal(err)
	}
	if msg := (actions{ctx: ctx, b: b, st: st}).AcceptRequest(th.ID)(); msg != nil {
		t.Fatalf("AcceptRequest = %+v, want nil", msg)
	}
	_, cached, err := st.Snapshot(ctx, snapshotMessages)
	if err != nil {
		t.Fatal(err)
	}
	if len(cached) != 1 || cached[0].Request {
		t.Fatalf("cached threads = %+v, want one that isn't a request", cached)
	}
	if _, ok := (actions{ctx: ctx, b: b, st: st}).AcceptRequest(1)().(ui.ErrorMsg); !ok {
		t.Fatal("accepting an unknown thread didn't fail")
	}
}

func TestMuteUpdatesTheCache(t *testing.T) {
	b := restoredFake(t)
	st := openStore(t)
	ctx := context.Background()
	_, threads, err := b.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutThreads(ctx, threads); err != nil {
		t.Fatal(err)
	}
	th := threads[0]
	if msg := (actions{ctx: ctx, b: b, st: st}).Mute(th.ID, !th.Muted)(); msg != nil {
		t.Fatalf("Mute = %+v, want nil", msg)
	}
	_, cached, err := st.Snapshot(ctx, snapshotMessages)
	if err != nil {
		t.Fatal(err)
	}
	if j := slices.IndexFunc(cached, func(t core.Thread) bool { return t.ID == th.ID }); j < 0 || cached[j].Muted == th.Muted {
		t.Fatalf("cached thread %d not changed", th.ID)
	}
	if _, ok := (actions{ctx: ctx, b: b, st: st}).Mute(1, true)().(ui.ErrorMsg); !ok {
		t.Fatal("muting an unknown thread didn't fail")
	}
}

func TestTypingFollowsTheSetting(t *testing.T) {
	b := restoredFake(t)
	if cmd := (actions{ctx: t.Context(), b: b}).Typing(1, true); cmd != nil {
		t.Fatal("typing sent with send_typing off")
	}
	_, threads, _ := b.Snapshot(t.Context())
	cmd := actions{ctx: t.Context(), b: b, sendTyping: true}.Typing(threads[0].ID, true)
	if cmd == nil || cmd() != nil {
		t.Fatal("typing not sent with send_typing on")
	}
}

func TestStartDMCachesOnlyAThreadThatExists(t *testing.T) {
	b := restoredFake(t)
	st := openStore(t)
	ctx := context.Background()
	a := actions{ctx: ctx, b: b, st: st, newDMs: new(newDMs)}

	found, ok := a.SearchUsers("priya")().(ui.SearchMsg)
	if !ok || found.Err != nil || found.Query != "priya" || len(found.Users) != 2 {
		t.Fatalf("SearchUsers = %+v", found)
	}
	for _, tc := range []struct {
		with   core.User
		cached bool
	}{
		{with: found.Users[0], cached: true},                                                      // a 1:1 thread
		{with: core.User{ID: 201, Username: "olivia.green", Name: "Olivia Green"}, cached: false}, // never messaged
	} {
		started, ok := a.StartDM(tc.with)().(ui.DMStartedMsg)
		if !ok || started.Err != nil || started.Thread.ID != core.ThreadID(tc.with.ID) {
			t.Fatalf("StartDM(%d) = %+v", tc.with.ID, started)
		}
		_, cached, err := st.Snapshot(ctx, snapshotMessages)
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.ContainsFunc(cached, func(t core.Thread) bool { return t.ID == started.Thread.ID }); got != tc.cached {
			t.Errorf("thread %d cached = %v, want %v", started.Thread.ID, got, tc.cached)
		}
	}
	if started := a.StartDM(core.User{ID: 999})().(ui.DMStartedMsg); started.Err == nil {
		t.Error("StartDM with an unknown user didn't fail")
	}
}
