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
	"fmt"
	"slices"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/rs/zerolog"

	"termeownal/internal/config"
	"termeownal/internal/core"
	"termeownal/internal/store"
	"termeownal/internal/ui"
)

// Run shows the UI until the user quits, keeping the cache st in sync with
// the backend b, restored from session s, then closes b. save, if not nil,
// saves the session as it changes: the seq ID once the events before it are
// stored, and the login data on SessionChanged and at exit.
// cfg holds the settings the UI's actions follow.
func Run(ctx context.Context, b core.Backend, st *store.Store, s core.Session, save func(core.Session) error, log zerolog.Logger, cfg config.Config) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	prog := tea.NewProgram(ui.New(actions{ctx: ctx, b: b, st: st, newDMs: new(newDMs), log: log, sendTyping: cfg.SendTyping, notify: cfg.Notify, notifyPreview: cfg.NotifyPreview}, time.Now), tea.WithContext(ctx))

	p := newPump(b, st, prog, log)
	p.session, p.save = s, save
	var wg sync.WaitGroup
	wg.Go(func() { p.run(ctx) })
	wg.Go(func() { p.connectLoop(ctx) })

	_, err := prog.Run()
	cancel()
	b.Close() // closes Events, which ends the pump
	wg.Wait()
	return err
}

// actions runs UI requests against the cache and the backend.
type actions struct {
	ctx           context.Context
	b             core.Backend
	st            *store.Store
	newDMs        *newDMs
	log           zerolog.Logger
	sendTyping    bool
	notify        bool
	notifyPreview bool
}

func (a actions) History(thread core.ThreadID, before core.MessageID, n int) tea.Cmd {
	return func() tea.Msg {
		msgs, more, err := a.history(thread, before, n)
		if err != nil {
			err = fmt.Errorf("load messages: %w", err)
		}
		return ui.HistoryMsg{Thread: thread, Before: before, Messages: msgs, More: more, Err: err}
	}
}

// history returns up to n messages older than before from the cache,
// fetching what it lacks from the backend. The newest page always comes
// from the backend, so opening a thread fills any gap since the last run.
func (a actions) history(thread core.ThreadID, before core.MessageID, n int) ([]core.Message, bool, error) {
	from := before
	if before != "" {
		msgs, more, err := a.st.History(a.ctx, thread, before, n)
		if err != nil || len(msgs) == n || !more {
			return msgs, more, err
		}
		// Fetch what's older than the oldest cached message the server knows.
		if i := slices.IndexFunc(msgs, func(m core.Message) bool { return m.State == core.Sent }); i >= 0 {
			from = msgs[i].ID
		}
	}
	page, more, err := a.b.History(a.ctx, thread, from, n)
	if err == nil {
		err = a.st.PutHistory(a.ctx, thread, from, page, more)
	}
	if err != nil {
		return nil, false, err
	}
	return a.st.History(a.ctx, thread, before, n)
}

// sendTimeout bounds one Send call, so a stalled one can't hold up the
// messages queued behind it.
const sendTimeout = 30 * time.Second

func (a actions) NewOTID() string { return a.b.NewOTID() }

// cacheLocal caches m, a message being sent, with its thread if it's the
// first in a new DM: otherwise a failed first message would be cached in
// a thread that isn't, and so never shown again.
func (a actions) cacheLocal(m core.Message) error {
	t, ok := a.newDMs.get(m.Thread)
	if !ok {
		return a.st.AddMessage(a.ctx, m)
	}
	if err := a.st.AddFirstMessage(a.ctx, t, m); err != nil {
		return err
	}
	a.newDMs.remove(m.Thread)
	return nil
}

// newDMs holds the empty threads StartDM returned, by ID, until their first
// message is cached.
type newDMs struct {
	mu      sync.Mutex
	threads map[core.ThreadID]core.Thread
}

func (n *newDMs) put(t core.Thread) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.threads == nil {
		n.threads = make(map[core.ThreadID]core.Thread)
	}
	n.threads[t.ID] = t
}

func (n *newDMs) get(id core.ThreadID) (core.Thread, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	t, ok := n.threads[id]
	return t, ok
}

func (n *newDMs) remove(id core.ThreadID) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.threads, id)
}

func (a actions) Send(m core.Message) tea.Cmd {
	return func() tea.Msg {
		// Cached first, so a failed send survives a restart. On a retry the
		// local copy is cached already and this does nothing.
		err := a.cacheLocal(m)
		if err == nil {
			ctx, cancel := context.WithTimeout(a.ctx, sendTimeout)
			err = a.b.Send(ctx, m.Thread, m.Text, m.OTID, m.ReplyTo.ID)
			cancel()
		}
		if err != nil {
			err = fmt.Errorf("send: %w", err)
		}
		return ui.SentMsg{Message: m, Err: err}
	}
}

// typingTimeout bounds a Typing call; upstream waits up to 5 s for its socket.
const typingTimeout = 10 * time.Second

// Typing tells the thread's members whether the user is typing, unless
// send_typing is off. Failures are only logged: typing is a hint.
// shortcut: each call runs in its own goroutine, so a start can overtake a
// stop and show the user typing until the other side's timeout; serialise
// the calls if that's noticed.
func (a actions) Typing(thread core.ThreadID, active bool) tea.Cmd {
	if !a.sendTyping {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(a.ctx, typingTimeout)
		defer cancel()
		if err := a.b.Typing(ctx, thread, active); err != nil {
			a.log.Debug().Err(err).Msg("typing not sent")
		}
		return nil
	}
}

// React sets or clears the user's reaction. The cache gets it from the
// echo, like a reaction from another device.
func (a actions) React(thread core.ThreadID, msg core.MessageID, emoji string, remove bool) tea.Cmd {
	return a.call("react", func(ctx context.Context) error { return a.b.React(ctx, thread, msg, emoji, remove) })
}

// Edit changes one of the user's messages; the cache gets it from the echo.
func (a actions) Edit(thread core.ThreadID, msg core.MessageID, text string) tea.Cmd {
	return a.call("edit", func(ctx context.Context) error { return a.b.Edit(ctx, thread, msg, text) })
}

// Unsend takes back one of the user's messages; the cache gets it from the
// echo.
func (a actions) Unsend(thread core.ThreadID, msg core.MessageID) tea.Cmd {
	return a.call("unsend", func(ctx context.Context) error { return a.b.Unsend(ctx, thread, msg) })
}

// Mute mutes or unmutes a thread. The cache is updated once Instagram
// accepts it, as an echo isn't certain.
func (a actions) Mute(thread core.ThreadID, muted bool) tea.Cmd {
	return a.call("mute", func(ctx context.Context) error {
		if err := a.b.Mute(ctx, thread, muted); err != nil {
			return err
		}
		return a.st.SetMuted(ctx, thread, muted)
	})
}

// AcceptRequest accepts a message request. Like Mute, it updates the cache
// itself.
func (a actions) AcceptRequest(thread core.ThreadID) tea.Cmd {
	return a.call("accept request", func(ctx context.Context) error {
		if err := a.b.AcceptRequest(ctx, thread); err != nil {
			return err
		}
		return a.st.SetRequest(ctx, thread, false)
	})
}

// SearchUsers finds people to message.
func (a actions) SearchUsers(query string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(a.ctx, sendTimeout)
		defer cancel()
		users, err := a.b.SearchUsers(ctx, query)
		if err != nil {
			err = fmt.Errorf("search: %w", err)
		}
		return ui.SearchMsg{Query: query, Users: users, Err: err}
	}
}

// StartDM gets the 1:1 thread with someone and caches it. A new DM's empty
// thread, which has no activity yet, is cached with its first message.
func (a actions) StartDM(with core.User) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(a.ctx, sendTimeout)
		defer cancel()
		t, err := a.b.StartDM(ctx, with)
		switch {
		case err != nil:
		case t.LastActivity.IsZero():
			a.newDMs.put(t)
		default:
			err = a.st.UpdateThread(ctx, t)
		}
		if err != nil {
			return ui.DMStartedMsg{Err: fmt.Errorf("open chat: %w", err)}
		}
		return ui.DMStartedMsg{Thread: t}
	}
}

// call runs f, bounded by sendTimeout, as a command that returns an ErrorMsg
// naming what if f fails.
func (a actions) call(what string, f func(context.Context) error) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(a.ctx, sendTimeout)
		defer cancel()
		if err := f(ctx); err != nil {
			return ui.ErrorMsg{Err: fmt.Errorf("%s: %w", what, err)}
		}
		return nil
	}
}

func (a actions) MarkRead(upTo core.Message) tea.Cmd {
	return func() tea.Msg {
		err := a.b.MarkRead(a.ctx, upTo)
		if err == nil {
			err = a.st.MarkRead(a.ctx, upTo.Thread, upTo.At)
		}
		if err != nil {
			return ui.ErrorMsg{Err: fmt.Errorf("mark read: %w", err)}
		}
		return nil
	}
}
