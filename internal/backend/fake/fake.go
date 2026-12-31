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

// Package fake is a deterministic core.Backend with canned threads, for
// running and testing termeownal without Instagram.
package fake

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"termeownal/internal/core"
)

// queueSize matches the buffered event queue of the real backend.
const queueSize = 64

// snapshotMessages is how many recent messages Snapshot returns per thread.
const snapshotMessages = 20

var errClosed = errors.New("fake: backend closed")

// Options configures a Backend. The zero value is valid.
type Options struct {
	// Now is the clock. Canned history ends at Now() when the Backend is
	// created. Defaults to time.Now; set it for reproducible timestamps.
	Now func() time.Time
	// IncomingEvery is how often, while connected, someone sends a message.
	// Zero disables incoming messages.
	IncomingEvery time.Duration
	// EchoDelay is how long the echo of a sent message takes to arrive.
	EchoDelay time.Duration
	// ReadAfter is how long after its echo a sent message is read by the
	// thread's first member. Zero means it never is.
	ReadAfter time.Duration
	// TypingFor is how long someone is shown typing before each incoming
	// message. Zero shows no typing.
	TypingFor time.Duration
}

// Backend is a fake core.Backend. It is safe for concurrent use.
type Backend struct {
	opts   Options
	events chan core.Event

	// ctx is cancelled by Close; wg tracks every goroutine that emits events
	// so Close can wait for them before closing the channel.
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// emitMu serialises event batches so a SeqAdvanced always follows its
	// own delta and sequence IDs reach the channel in increasing order.
	emitMu sync.Mutex
	seq    int64

	mu       sync.Mutex
	closed   bool
	auth     core.AuthData // nil until Restore
	threads  []*seedThread
	sentOTID map[string]bool
	nextOTID int64
	nextMID  int64
	rng      *rand.Rand
}

var _ core.Backend = (*Backend)(nil)

// New returns a Backend loaded with the canned threads.
func New(opts Options) *Backend {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Backend{
		opts:     opts,
		events:   make(chan core.Event, queueSize),
		ctx:      ctx,
		cancel:   cancel,
		threads:  seedData(opts.Now()),
		sentOTID: make(map[string]bool),
		rng:      rand.New(rand.NewPCG(3, 4)),
	}
}

// Restore accepts a session whose auth came from Authenticator.
func (b *Backend) Restore(_ context.Context, s core.Session) error {
	if !strings.HasPrefix(string(s.Auth), authPrefix) {
		return fmt.Errorf("fake: restore: %w", core.ErrSessionExpired)
	}
	b.mu.Lock()
	b.auth = slices.Clone(s.Auth)
	b.mu.Unlock()
	b.emitMu.Lock()
	b.seq = s.SeqID
	b.emitMu.Unlock()
	return nil
}

// Snapshot returns the logged-in user and every thread, most recent first,
// each with its newest messages.
func (b *Backend) Snapshot(context.Context) (core.User, []core.Thread, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.readyLocked(); err != nil {
		return core.User{}, nil, err
	}
	threads := make([]core.Thread, len(b.threads))
	for i, t := range b.threads {
		threads[i] = t.view()
	}
	slices.SortStableFunc(threads, func(a, b core.Thread) int { return b.LastActivity.Compare(a.LastActivity) })
	return me, threads, nil
}

// History pages backwards through a thread's messages.
func (b *Backend) History(_ context.Context, thread core.ThreadID, before core.MessageID, n int) ([]core.Message, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := b.threadLocked(thread)
	if _, ok := b.newDMLocked(thread); ok {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	end := len(t.history)
	if before != "" {
		end = slices.IndexFunc(t.history, func(m core.Message) bool { return m.ID == before })
		if end < 0 {
			return nil, false, fmt.Errorf("fake: history: unknown message %q", before)
		}
	}
	start := max(0, end-n)
	return slices.Clone(t.history[start:end]), start > 0, nil
}

// NewOTID returns a fresh offline threading ID.
func (b *Backend) NewOTID() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextOTID++
	return fmt.Sprintf("fake-otid-%d", b.nextOTID)
}

// Send queues the echo of text after EchoDelay, and its read receipt after
// ReadAfter more. A repeated OTID is accepted but not sent again.
func (b *Backend) Send(_ context.Context, thread core.ThreadID, text, otid string, replyTo core.MessageID) error {
	if text == "" || otid == "" {
		return errors.New("fake: send: empty text or OTID")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := b.threadLocked(thread)
	created := false
	if u, ok := b.newDMLocked(thread); ok {
		// The first message creates the thread, as on Instagram.
		t = &seedThread{Thread: core.Thread{ID: thread, Title: defaultTitle([]core.User{u}), Members: []core.User{u}, ReadUpTo: map[core.UserID]time.Time{}}}
		b.threads = append(b.threads, t)
		created, err = true, nil
	}
	if err != nil {
		return err
	}
	m := core.Message{Thread: thread, Sender: me.ID, Text: text, OTID: otid}
	if replyTo != "" {
		i := slices.IndexFunc(t.history, func(m core.Message) bool { return m.ID == replyTo })
		if i < 0 {
			return fmt.Errorf("fake: send: unknown message %q", replyTo)
		}
		m.ReplyTo = quote(t.history[i])
	}
	if b.sentOTID[otid] {
		return nil
	}
	b.sentOTID[otid] = true
	reader := t.Members[0].ID
	return b.goLocked(func() {
		if !b.sleep(b.opts.EchoDelay) {
			return
		}
		echo, err := b.addMessage(m)
		if err != nil {
			return
		}
		evs := []core.Event{core.MessageAdded{Message: echo}}
		if created {
			// Like the Instagram backend, which looks up a thread it hasn't
			// seen before applying the echo.
			evs = slices.Insert(evs, 0, core.Event(core.ThreadUpdated{Thread: b.view(thread)}))
		}
		if b.emitDelta(b.ctx, evs...) != nil ||
			b.opts.ReadAfter <= 0 || !b.sleep(b.opts.ReadAfter) {
			return
		}
		b.mu.Lock()
		t.ReadUpTo[reader] = echo.At
		b.mu.Unlock()
		_ = b.emitDelta(b.ctx, core.ReadReceipt{Thread: thread, User: reader, UpTo: echo.At})
	})
}

// React sets the user's reaction to msg, or with remove clears it, and
// queues the echo after EchoDelay.
func (b *Backend) React(_ context.Context, thread core.ThreadID, msg core.MessageID, emoji string, remove bool) error {
	if emoji == "" {
		return errors.New("fake: react: empty emoji")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := b.threadLocked(thread)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(t.history, func(m core.Message) bool { return m.ID == msg })
	if i < 0 {
		return fmt.Errorf("fake: react: unknown message %q", msg)
	}
	// A new slice, since Snapshot and History hand out shallow copies.
	rs := slices.DeleteFunc(slices.Clone(t.history[i].Reactions), func(r core.Reaction) bool { return r.User == me.ID })
	var echo core.Event = core.ReactionRemoved{Thread: thread, Message: msg, User: me.ID}
	if !remove {
		b.nextMID++
		r := core.Reaction{User: me.ID, Emoji: emoji, ID: fmt.Sprintf("mid.$fakereaction.%d", b.nextMID)}
		rs = append(rs, r)
		echo = core.ReactionAdded{Thread: thread, Message: msg, Reaction: r}
	}
	t.history[i].Reactions = rs
	return b.echoLocked(echo)
}

// Edit replaces the text of one of the user's messages and queues the echo
// after EchoDelay.
func (b *Backend) Edit(_ context.Context, thread core.ThreadID, msg core.MessageID, text string) error {
	if text == "" {
		return errors.New("fake: edit: empty text")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	m, err := b.ownMessageLocked(thread, msg)
	if err != nil {
		return fmt.Errorf("fake: edit: %w", err)
	}
	m.Text, m.EditedAt = text, b.opts.Now()
	return b.echoLocked(core.MessageEdited{Thread: thread, Message: msg, Text: text, At: m.EditedAt})
}

// Unsend takes back one of the user's messages and queues the echo after
// EchoDelay.
func (b *Backend) Unsend(_ context.Context, thread core.ThreadID, msg core.MessageID) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	m, err := b.ownMessageLocked(thread, msg)
	if err != nil {
		return fmt.Errorf("fake: unsend: %w", err)
	}
	m.Text, m.Label, m.ContentType, m.Forwarded, m.Reactions, m.Unsent = "", "", "", false, nil, true
	return b.echoLocked(core.MessageUnsent{Thread: thread, Message: msg})
}

// Mute mutes or unmutes a thread and queues the echo after EchoDelay.
func (b *Backend) Mute(_ context.Context, thread core.ThreadID, muted bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := b.threadLocked(thread)
	if err != nil {
		return fmt.Errorf("fake: mute: %w", err)
	}
	t.Muted = muted
	return b.echoLocked(core.ThreadMuted{Thread: thread, Muted: muted})
}

// AcceptRequest accepts a message request and queues the echo after
// EchoDelay.
func (b *Backend) AcceptRequest(_ context.Context, thread core.ThreadID) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := b.threadLocked(thread)
	if err != nil {
		return fmt.Errorf("fake: accept request: %w", err)
	}
	t.Request = false
	return b.echoLocked(core.ThreadRequest{Thread: thread})
}

// ownMessageLocked finds one of the user's messages that isn't unsent.
func (b *Backend) ownMessageLocked(thread core.ThreadID, msg core.MessageID) (*core.Message, error) {
	t, err := b.threadLocked(thread)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(t.history, func(m core.Message) bool { return m.ID == msg })
	if i < 0 || t.history[i].Sender != me.ID || t.history[i].Unsent {
		return nil, fmt.Errorf("no message %q of the user's", msg)
	}
	return &t.history[i], nil
}

// echoLocked queues ev as a delta after EchoDelay.
func (b *Backend) echoLocked(ev core.Event) error {
	return b.goLocked(func() {
		if b.sleep(b.opts.EchoDelay) {
			_ = b.emitDelta(b.ctx, ev)
		}
	})
}

// sleep waits for d, or returns false once Close is called.
func (b *Backend) sleep(d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-b.ctx.Done():
		return false
	}
}

// MarkRead clears the thread's unread flag.
func (b *Backend) MarkRead(_ context.Context, upTo core.Message) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := b.threadLocked(upTo.Thread)
	if err != nil {
		return err
	}
	t.Unread = false
	return nil
}

// Typing checks the thread exists; nobody sees it.
func (b *Backend) Typing(_ context.Context, thread core.ThreadID, _ bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, err := b.threadLocked(thread)
	return err
}

// Connect reports Connected, then delivers incoming messages every
// IncomingEvery until ctx is cancelled or Close is called.
func (b *Backend) Connect(ctx context.Context) error {
	b.mu.Lock()
	err := b.readyLocked()
	if err == nil {
		b.wg.Add(1)
	}
	b.mu.Unlock()
	if err != nil {
		return err
	}
	defer b.wg.Done()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(b.ctx, cancel)()

	if err := b.emit(ctx, core.StatusChanged{Status: core.Connected}); err != nil {
		return b.connectErr(ctx)
	}
	if b.opts.IncomingEvery <= 0 {
		<-ctx.Done()
		return b.connectErr(ctx)
	}
	tick := time.NewTicker(b.opts.IncomingEvery)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			m := b.pick()
			if b.opts.TypingFor > 0 {
				if b.emit(ctx, core.Typing{Thread: m.Thread, User: m.Sender, Active: true}) != nil {
					return b.connectErr(ctx)
				}
				select {
				case <-time.After(b.opts.TypingFor):
				case <-ctx.Done():
					return b.connectErr(ctx)
				}
			}
			m, err := b.addMessage(m)
			if err == nil {
				err = b.emitDelta(ctx, core.MessageAdded{Message: m})
			}
			if err != nil {
				return b.connectErr(ctx)
			}
		case <-ctx.Done():
			return b.connectErr(ctx)
		}
	}
}

// connectErr is Connect's result once ctx is done: nil after Close.
func (b *Backend) connectErr(ctx context.Context) error {
	if b.ctx.Err() != nil {
		return nil
	}
	return ctx.Err()
}

// Events returns the event channel. Close closes it.
func (b *Backend) Events() <-chan core.Event { return b.events }

// ExportAuth returns the auth passed to Restore, even after Close.
func (b *Backend) ExportAuth() (core.AuthData, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.auth == nil {
		return nil, fmt.Errorf("fake: not restored: %w", core.ErrSessionExpired)
	}
	return slices.Clone(b.auth), nil
}

// Close stops all activity, waits for it, and closes the Events channel.
func (b *Backend) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	b.mu.Unlock()

	b.cancel()
	b.wg.Wait()
	close(b.events)
}

// searchLimit is the most people SearchUsers returns.
const searchLimit = 10

// SearchUsers finds people whose username or name contains query, ignoring
// case: those the user has threads with, then strangers, then those whose
// requests are waiting.
func (b *Backend) SearchUsers(_ context.Context, query string) ([]core.User, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.readyLocked(); err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil, nil
	}
	var found []core.User
	for _, u := range slices.Concat(people, strangers, requesters) {
		if strings.Contains(strings.ToLower(u.Username), q) || strings.Contains(strings.ToLower(u.Name), q) {
			found = append(found, u)
		}
	}
	return found[:min(len(found), searchLimit)], nil
}

// StartDM returns the 1:1 thread with someone, or an empty one if they have
// never talked.
func (b *Backend) StartDM(_ context.Context, with core.User) (core.Thread, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	id := core.ThreadID(with.ID)
	if t, err := b.threadLocked(id); err == nil {
		return t.view(), nil
	} else if rerr := b.readyLocked(); rerr != nil {
		return core.Thread{}, rerr
	}
	if _, ok := b.newDMLocked(id); !ok {
		return core.Thread{}, fmt.Errorf("fake: start DM: unknown user %d", with.ID)
	}
	return core.Thread{ID: id, Title: defaultTitle([]core.User{with}), Members: []core.User{with}}, nil
}

// newDMLocked returns the person a 1:1 thread with key id would be with, if
// the backend is ready and there's no such thread yet: on Instagram, the
// first message creates it.
func (b *Backend) newDMLocked(id core.ThreadID) (core.User, bool) {
	if b.readyLocked() != nil || slices.ContainsFunc(b.threads, func(t *seedThread) bool { return t.ID == id }) {
		return core.User{}, false
	}
	everyone := slices.Concat(people, strangers, requesters)
	i := slices.IndexFunc(everyone, func(u core.User) bool { return core.ThreadID(u.ID) == id })
	if i < 0 {
		return core.User{}, false
	}
	return everyone[i], true
}

// view returns a copy of a thread as Snapshot shows it, or the zero Thread
// if there is no such thread.
func (b *Backend) view(id core.ThreadID) core.Thread {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, t := range b.threads {
		if t.ID == id {
			return t.view()
		}
	}
	return core.Thread{}
}

// readyLocked reports why the backend can't be used, if it can't.
func (b *Backend) readyLocked() error {
	switch {
	case b.closed:
		return errClosed
	case b.auth == nil:
		return fmt.Errorf("fake: not restored: %w", core.ErrSessionExpired)
	}
	return nil
}

// threadLocked finds a thread, checking that the backend is ready first.
func (b *Backend) threadLocked(id core.ThreadID) (*seedThread, error) {
	if err := b.readyLocked(); err != nil {
		return nil, err
	}
	for _, t := range b.threads {
		if t.ID == id {
			return t, nil
		}
	}
	return nil, fmt.Errorf("fake: unknown thread %d", id)
}

// goLocked runs f in a goroutine that Close waits for.
func (b *Backend) goLocked(f func()) error {
	if b.closed {
		return errClosed
	}
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		f()
	}()
	return nil
}

// pick makes up a message from someone else in a random thread.
func (b *Backend) pick() core.Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	inbox := slices.DeleteFunc(slices.Clone(b.threads), func(t *seedThread) bool { return t.Request })
	t := inbox[b.rng.IntN(len(inbox))]
	sender := t.Members[b.rng.IntN(len(t.Members))].ID
	text := lines[b.rng.IntN(len(lines))]
	return core.Message{Thread: t.ID, Sender: sender, Text: text}
}

// addMessage gives m an ID and time and appends it to its thread's history.
func (b *Backend) addMessage(m core.Message) (core.Message, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := b.threadLocked(m.Thread)
	if err != nil {
		return core.Message{}, err
	}
	b.nextMID++
	m.ID = core.MessageID(fmt.Sprintf("mid.$fakelive.%d", b.nextMID))
	m.At = b.opts.Now()
	m.ContentType = contentText
	t.history = append(t.history, m)
	t.LastActivity = m.At
	if m.Sender != me.ID {
		t.Unread = true
	}
	return m, nil
}

// emitDelta sends evs followed by their SeqAdvanced, as upstream does for a
// one-delta batch.
func (b *Backend) emitDelta(ctx context.Context, evs ...core.Event) error {
	b.emitMu.Lock()
	defer b.emitMu.Unlock()
	for _, ev := range evs {
		if err := b.sendLocked(ctx, ev); err != nil {
			return err
		}
	}
	b.seq++
	return b.sendLocked(ctx, core.SeqAdvanced{SeqID: b.seq, At: b.opts.Now()})
}

// emit sends one event that has no sequence ID.
func (b *Backend) emit(ctx context.Context, ev core.Event) error {
	b.emitMu.Lock()
	defer b.emitMu.Unlock()
	return b.sendLocked(ctx, ev)
}

// sendLocked blocks until ev is queued or ctx is done; it never drops ev.
func (b *Backend) sendLocked(ctx context.Context, ev core.Event) error {
	select {
	case b.events <- ev:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
