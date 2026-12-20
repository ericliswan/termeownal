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

package instagram

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"go.mau.fi/mautrix-meta/pkg/instameow"
	"go.mau.fi/mautrix-meta/pkg/instameow/slidetypes"
	"go.mau.fi/mautrix-meta/pkg/messagix/httpclient"

	"termeownal/internal/core"
)

func TestSearchUsers(t *testing.T) {
	f := newFakeUpstream(t)
	f.found = []*slidetypes.SearchResult{
		{InteropMessagingUserFBID: int64(dave.ID), Username: dave.Username, FullName: "Dave Example", PK: "9009"},
		nil,
		{Username: "no.fbid", PK: "9010"},
		{InteropMessagingUserFBID: int64(testMe.ID), Username: testMe.Username},
		{InteropMessagingUserFBID: int64(alice.ID), Username: alice.Username},
	}
	b := newTestBackend(t, f, testSession(testState, 400))
	f.takeCalls()

	got, err := b.SearchUsers(t.Context(), "  da ")
	if err != nil {
		t.Fatal(err)
	}
	want := []core.User{{ID: dave.ID, Username: dave.Username, Name: "Dave Example"}, {ID: alice.ID, Username: alice.Username}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("found %+v, want %+v", got, want)
	}
	if calls, _ := f.takeCalls(); !slices.Equal(calls, []string{"SearchUsers da"}) {
		t.Errorf("calls = %q", calls)
	}

	if got, err := b.SearchUsers(t.Context(), " "); err != nil || got != nil {
		t.Errorf("blank query: %v, %v", got, err)
	}
	if calls, _ := f.takeCalls(); len(calls) != 0 {
		t.Errorf("blank query: calls = %q", calls)
	}

	f.fail["SearchUsers da"] = httpclient.ErrRateLimited
	if _, err := b.SearchUsers(t.Context(), "da"); !errors.Is(err, core.ErrRateLimited) {
		t.Errorf("err = %v, want ErrRateLimited", err)
	}
}

func TestStartDMWithAnExistingThread(t *testing.T) {
	f := newFakeUpstream(t)
	alicesThread := f.mailbox.Mailbox.ThreadsByFolder.Edges[0].Node.AsIGDirectThread
	f.ids[int64(alice.ID)] = &instameow.ThreadIGIDs{ShortID: alicesThread.ID, LongID: alicesThread.ThreadID}
	f.threads[alicesThread.ID] = alicesThread
	b := newTestBackend(t, f, testSession(testState, 400))
	f.takeCalls()

	got, err := b.StartDM(t.Context(), alice)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, fixtureThreads[0]) {
		t.Errorf("thread:\n got %+v\nwant %+v", got, fixtureThreads[0])
	}
	if calls, _ := f.takeCalls(); !slices.Equal(calls, []string{"FetchThreadID 10000000000000001", "GetThread 3400000000000001"}) {
		t.Errorf("calls = %q", calls)
	}
	// Its IDs are known now.
	if err := b.Send(t.Context(), got.ID, "placeholder sent", "7000000000000000001", ""); err != nil {
		t.Fatal(err)
	}
	if calls, _ := f.takeCalls(); !slices.Equal(calls, []string{"SendMessage"}) {
		t.Errorf("send: calls = %q", calls)
	}
}

func TestStartDMFails(t *testing.T) {
	f := newFakeUpstream(t)
	f.fail["FetchThreadID 10000000000000009"] = errors.New("fake network error")
	b := newTestBackend(t, f, testSession(testState, 400))
	if _, err := b.StartDM(t.Context(), dave); err == nil {
		t.Fatal("no error")
	}
	// A failed lookup doesn't make the thread a new DM.
	if b.isNewDM(core.ThreadID(dave.ID)) {
		t.Error("dave is a new DM")
	}
}

func TestStartDMWithSomeoneNew(t *testing.T) {
	f := newFakeUpstream(t)
	f.threads["3400000000000009"] = &slidetypes.ThreadInfo{
		ID: "3400000000000009", ThreadKey: int64(dave.ID), ThreadID: "340282366841710300949128000000000000009",
		ThreadSubtype: slidetypes.ThreadSubtypeDirect,
		Users:         []*slidetypes.User{{InteropMessagingUserFBID: int64(dave.ID), Username: dave.Username}},
	}
	b := newTestBackend(t, f, testSession(testState, 400))
	f.takeCalls()
	key := core.ThreadID(dave.ID)

	got, err := b.StartDM(t.Context(), dave)
	if err != nil {
		t.Fatal(err)
	}
	want := core.Thread{ID: key, Title: dave.Username, Members: []core.User{dave}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("thread:\n got %+v\nwant %+v", got, want)
	}
	f.takeCalls()

	// Nothing to look up until the thread exists.
	if msgs, more, err := b.History(t.Context(), key, "", 20); err != nil || msgs != nil || more {
		t.Errorf("history: %v, %v, %v", msgs, more, err)
	}
	if err := b.Typing(t.Context(), key, true); err == nil {
		t.Error("typing: no error")
	}
	if calls, _ := f.takeCalls(); len(calls) != 0 {
		t.Errorf("history and typing: calls = %q", calls)
	}

	// The first message goes to the user.
	if err := b.Send(t.Context(), key, "placeholder sent", "7000000000000000001", ""); err != nil {
		t.Fatal(err)
	}
	calls, reqs := f.takeCalls()
	if !slices.Equal(calls, []string{"SendMessage"}) {
		t.Fatalf("send: calls = %q", calls)
	}
	req := reqs[0].(*slidetypes.SendTextRequest)
	if req.IGThreadIGID != nil || !slices.Equal(req.RecipientIGIDs, []string{"10000000000000009"}) {
		t.Errorf("sent to thread %v, recipients %q", req.IGThreadIGID, req.RecipientIGIDs)
	}

	// Its echo names a thread not seen before, which is looked up.
	handle(t, b, delta(t, `{"__typename":"SlideUQPPNewMessage","thread_fbid":"3400000000000009","message":{"message_id":"mid.$live1","sender_fbid":"100","content_type":"TEXT","timestamp_ms":"1767225700000","text_body":"placeholder sent","offline_threading_id":"7000000000000000001"}}`))
	expect(t, b,
		core.ThreadUpdated{Thread: core.Thread{ID: key, Title: dave.Username, Members: []core.User{dave}, Unread: true}},
		core.MessageAdded{Message: core.Message{ID: "mid.$live1", Thread: key, Sender: testMe.ID, At: time.UnixMilli(1767225700000), Text: "placeholder sent", ContentType: "TEXT", OTID: "7000000000000000001"}},
	)
	f.takeCalls()

	// Then later messages go to the thread.
	if err := b.Send(t.Context(), key, "placeholder sent", "7000000000000000002", ""); err != nil {
		t.Fatal(err)
	}
	_, reqs = f.takeCalls()
	req = reqs[0].(*slidetypes.SendTextRequest)
	if req.IGThreadIGID == nil || *req.IGThreadIGID != "3400000000000009" || req.RecipientIGIDs != nil {
		t.Errorf("sent to thread %v, recipients %q", req.IGThreadIGID, req.RecipientIGIDs)
	}
}

// After a restart the backend no longer knows a new DM StartDM found, but
// the app may still have its cached thread with a failed first message.
func TestNewDMAfterRestart(t *testing.T) {
	f := newFakeUpstream(t)
	b := newTestBackend(t, f, testSession(testState, 400))
	f.takeCalls()
	key := core.ThreadID(dave.ID)

	if msgs, more, err := b.History(t.Context(), key, "", 20); err != nil || msgs != nil || more {
		t.Errorf("history: %v, %v, %v", msgs, more, err)
	}
	// It might be a group, whose key is its short ID.
	if calls, _ := f.takeCalls(); !slices.Equal(calls, []string{"FetchThreadID 10000000000000009", "GetThread 10000000000000009"}) {
		t.Errorf("history: calls = %q", calls)
	}

	if err := b.Send(t.Context(), key, "placeholder sent", "7000000000000000001", ""); err != nil {
		t.Fatal(err)
	}
	calls, reqs := f.takeCalls()
	if !slices.Equal(calls, []string{"SendMessage"}) {
		t.Fatalf("send: calls = %q", calls)
	}
	req := reqs[0].(*slidetypes.SendTextRequest)
	if req.IGThreadIGID != nil || !slices.Equal(req.RecipientIGIDs, []string{"10000000000000009"}) {
		t.Errorf("sent to thread %v, recipients %q", req.IGThreadIGID, req.RecipientIGIDs)
	}
}

func TestThreadLookupFails(t *testing.T) {
	f := newFakeUpstream(t)
	f.fail["FetchThreadID 10000000000000009"] = errors.New("fake network error")
	b := newTestBackend(t, f, testSession(testState, 400))
	key := core.ThreadID(dave.ID)

	if _, _, err := b.History(t.Context(), key, "", 20); err == nil {
		t.Error("history: no error")
	}
	f.fail["FetchThreadID 10000000000000009"] = errors.New("fake network error")
	if err := b.Send(t.Context(), key, "placeholder sent", "7000000000000000001", ""); err == nil {
		t.Error("send: no error")
	}
	// Only Instagram saying there's no thread makes it a new DM.
	if b.isNewDM(key) {
		t.Error("dave is a new DM")
	}

	// It must not be a group either, which a cancelled lookup can't tell.
	f.takeCalls()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := b.History(ctx, key, "", 20); err == nil {
		t.Error("cancelled history: no error")
	}
	if calls, _ := f.takeCalls(); slices.Contains(calls, "GetThread 10000000000000009") {
		t.Errorf("cancelled history: calls = %q", calls)
	}
	if b.isNewDM(key) {
		t.Error("cancelled history: dave is a new DM")
	}
}
