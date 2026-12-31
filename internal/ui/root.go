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

// Package ui is the Bubble Tea front end. It sees only core types and
// tea.Msgs; all backend work runs as tea.Cmds that Actions provides.
package ui

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"termeownal/internal/core"
	"termeownal/internal/ui/chat"
	"termeownal/internal/ui/composer"
	"termeownal/internal/ui/emoji"
	"termeownal/internal/ui/overlay"
	"termeownal/internal/ui/theme"
	"termeownal/internal/ui/threadlist"
)

// Smallest usable terminal.
const minWidth, minHeight = 60, 15

const historyPage = 50

// echoTimeout is how long a message the service accepted waits for its echo
// before it's marked failed.
const echoTimeout = 30 * time.Second

// Actions runs backend calls for the UI. Each returns a tea.Cmd whose result
// comes back as the message named in its doc.
type Actions interface {
	// History loads older messages; returns a HistoryMsg.
	History(thread core.ThreadID, before core.MessageID, n int) tea.Cmd
	// NewOTID returns the OTID for a new message.
	NewOTID() string
	// Send caches m, a local message, and sends it; returns a SentMsg. It
	// counts as sent when its echo, with the same OTID, arrives as a
	// core.MessageAdded. Sending m again can't create a duplicate.
	Send(m core.Message) tea.Cmd
	// MarkRead marks upTo's thread read up to upTo, on the service and in
	// the cache; returns an ErrorMsg if that fails, otherwise nil.
	MarkRead(upTo core.Message) tea.Cmd
	// Typing tells thread's members whether the user is typing; returns
	// nil.
	Typing(thread core.ThreadID, active bool) tea.Cmd
	// React sets the user's reaction to msg, or with remove clears emoji,
	// their current one; returns an ErrorMsg if that fails, otherwise nil.
	// It comes back as a core.ReactionAdded or core.ReactionRemoved.
	React(thread core.ThreadID, msg core.MessageID, emoji string, remove bool) tea.Cmd
	// Edit replaces the text of msg, one of the user's; returns an ErrorMsg
	// if that fails, otherwise nil. It comes back as a core.MessageEdited.
	Edit(thread core.ThreadID, msg core.MessageID, text string) tea.Cmd
	// Unsend takes back msg, one of the user's, for everyone; returns an
	// ErrorMsg if that fails, otherwise nil. It comes back as a
	// core.MessageUnsent.
	Unsend(thread core.ThreadID, msg core.MessageID) tea.Cmd
	// Mute mutes or unmutes thread, on the service and in the cache;
	// returns an ErrorMsg if that fails, otherwise nil.
	Mute(thread core.ThreadID, muted bool) tea.Cmd
	// AcceptRequest accepts a message request, on the service and in the
	// cache; returns an ErrorMsg if that fails, otherwise nil.
	AcceptRequest(thread core.ThreadID) tea.Cmd
	// Notify shows a desktop notification; returns nil. app may leave body
	// out (notify_preview).
	Notify(title, body string) tea.Cmd
	// SearchUsers finds people to message; returns a SearchMsg.
	SearchUsers(query string) tea.Cmd
	// StartDM gets the 1:1 thread with someone SearchUsers found, empty if
	// they have never talked; returns a DMStartedMsg.
	StartDM(with core.User) tea.Cmd
}

// SnapshotMsg carries the account and threads, each with its newest
// messages: first from the cache, then from the backend. app sends it.
type SnapshotMsg struct {
	Me      core.User
	Threads []core.Thread
}

// HistoryMsg is the result of Actions.History.
type HistoryMsg struct {
	Thread core.ThreadID
	// Before is the History call's before: empty for the newest page.
	Before   core.MessageID
	Messages []core.Message
	More     bool
	Err      error
}

// SentMsg is the result of Actions.Send. Err is nil if the service accepted
// the message.
type SentMsg struct {
	Message core.Message
	Err     error
}

// SearchMsg is the result of Actions.SearchUsers for Query.
type SearchMsg struct {
	Query string
	Users []core.User
	Err   error
}

// DMStartedMsg is the result of Actions.StartDM.
type DMStartedMsg struct {
	Thread core.Thread
	Err    error
}

// searchDelay is how long the new message box waits after the last key
// before it searches, so typing a name runs one search, not one per letter.
const searchDelay = 300 * time.Millisecond

// searchDueMsg fires searchDelay after query change number gen.
type searchDueMsg struct{ gen int }

// echoTimeoutMsg fires echoTimeout after the service accepted msg.
type echoTimeoutMsg struct{ msg core.Message }

// Typing: someone's typing shows for typingShown after their last start
// (upstream's timeout); the user's is sent again every typingRefresh while
// they type, and stopped typingIdle after their last edit.
const (
	typingShown   = 6 * time.Second
	typingRefresh = 4 * time.Second
	typingIdle    = 5 * time.Second
)

// typingShownMsg fires typingShown after user's start number gen.
type typingShownMsg struct {
	thread core.ThreadID
	user   core.UserID
	gen    int
}

// typingIdleMsg fires typingIdle after composer edit number gen.
type typingIdleMsg struct{ gen int }

// reactFailedMsg undoes the reaction the user set to msg, restoring prev,
// which has no Emoji if they had none.
type reactFailedMsg struct {
	thread core.ThreadID
	msg    core.MessageID
	prev   core.Reaction
	err    error
}

// muteFailedMsg puts back prev, thread's muted state before the user
// changed it, after the call failed with err.
type muteFailedMsg struct {
	thread core.ThreadID
	prev   bool
	err    error
}

// acceptedMsg is the result of accepting a message request.
type acceptedMsg struct {
	thread core.ThreadID
	err    error
}

// restoreMsg puts back prev, a message the user's edit or unsend changed,
// after the call failed with err.
type restoreMsg struct {
	prev core.Message
	err  error
}

var errNoEcho = errors.New("send: no confirmation from the server")

// ErrorMsg reports a failed action. It shows in the status bar until the
// next key press.
type ErrorMsg struct{ Err error }

type pane int

const (
	paneThreads pane = iota
	paneChat
	paneComposer
)

// threadState is a thread with its loaded messages in Thread.Messages,
// oldest first.
type threadState struct {
	core.Thread
	more    bool // older messages exist
	loading bool // a History call is running
	fetched bool // the newest page has been loaded since start
	// typing maps each member typing now to the number of their last start.
	typing map[core.UserID]int
}

func (st *threadState) typers() []core.UserID {
	return slices.Collect(maps.Keys(st.typing))
}

// Model is the top-level UI model.
type Model struct {
	act Actions
	now func() time.Time

	me      core.User
	threads map[core.ThreadID]*threadState

	list threadlist.Model
	// requests is set while list shows the message requests instead of the
	// inbox. accepting is the request being accepted, 0 for none.
	requests  bool
	accepting core.ThreadID
	// filtering is set while the user types filter, which limits list to
	// the threads that match it.
	filtering bool
	filter    string

	chat     chat.Model
	composer composer.Model
	focus    pane
	// reply is the message the composer's next message replies to; its ID
	// is empty for none.
	reply core.Quote
	// editing is the message the composer's text replaces; its ID is empty
	// for none. It and reply are never both set.
	editing core.Message

	// outbox holds local messages to send, oldest first; the first is being
	// sent. One at a time, so they arrive in order.
	outbox []core.Message

	// tick is tea.Tick; tests replace it to hold timers until they fire them.
	tick func(time.Duration, func(time.Time) tea.Msg) tea.Cmd

	// blurred is set while the terminal reports it isn't focused. One that
	// doesn't report focus counts as focused.
	blurred bool

	// typingStarts numbers others' starts of typing, and edits the
	// composer's edits. typingTo is the thread told the user is typing, 0
	// for none, last at typingAt.
	typingStarts, edits int
	typingTo            core.ThreadID
	typingAt            time.Time

	width, height int
	status        core.Status
	authErr       error
	errText       string
	help          bool
	// reactTo is the message the reaction picker is open for; its ID is
	// empty while the picker is closed.
	reactTo core.Message
	picker  overlay.Picker
	// unsendTo is the message waiting for the user to confirm unsending it;
	// its ID is empty for none.
	unsendTo core.Message
	// newDM is set while the new message box is open; searchGen numbers
	// its query's changes. opening names the person whose thread StartDM is
	// getting, "" for none.
	newDM     bool
	search    overlay.Search
	searchGen int
	opening   string
	// members is the thread whose member list is open, 0 for none, scrolled
	// to row membersTop.
	members    core.ThreadID
	membersTop int
}

// New returns the UI. now is the clock used to label times.
func New(act Actions, now func() time.Time) Model {
	return Model{
		act:      act,
		now:      now,
		tick:     tea.Tick,
		threads:  make(map[core.ThreadID]*threadState),
		list:     threadlist.New(now),
		chat:     chat.New(now),
		composer: composer.New(),
	}
}

// Init does nothing: app sends the threads as SnapshotMsgs.
func (m Model) Init() tea.Cmd { return nil }

// Update handles input, action results and core events, then moves out of
// the composer if the open thread turned out to be a request, and marks the
// open thread read if the user can see it.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	nm := next.(Model)
	var stop tea.Cmd
	if id, ok := nm.chat.Thread(); ok && nm.focus == paneComposer && nm.isRequest(id) {
		nm.setReply(core.Quote{})
		stop = tea.Batch(nm.stopTyping(), nm.setFocus(paneChat))
	}
	read := nm.markRead()
	return nm, tea.Batch(cmd, stop, read)
}

func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.FocusMsg:
		m.blurred = false
	case tea.BlurMsg:
		m.blurred = true
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.layout()
		return m, nil
	case tea.KeyPressMsg:
		return m.key(msg)
	case tea.PasteMsg:
		return m.paste(msg)
	case composer.SubmitMsg:
		id, ok := m.chat.Thread()
		if !ok {
			return m, nil
		}
		if target := m.editing; target.ID != "" {
			m.setReply(core.Quote{})
			if msg.Text == target.Text {
				return m, nil
			}
			return m, m.change(target, func(o *core.Message) {
				o.Text = msg.Text
				// Not now: the server's clock may be behind, and its echo must apply.
				if o.EditedAt.IsZero() {
					o.EditedAt = o.At
				}
			}, m.act.Edit(target.Thread, target.ID, msg.Text))
		}
		otid := m.act.NewOTID()
		local := core.Message{ID: core.MessageID("local:" + otid), Thread: id, Sender: m.me.ID, At: m.now(),
			Text: msg.Text, OTID: otid, State: core.Sending, ReplyTo: m.reply}
		m.setReply(core.Quote{})
		m.addMessage(local)
		m.refresh()
		return m, m.enqueue(local)
	case SentMsg:
		if len(m.outbox) > 0 {
			m.outbox = m.outbox[1:]
		}
		var cmds []tea.Cmd
		if msg.Err != nil {
			// The echo can beat an error, e.g. a timeout after the server
			// got the message; then it was sent.
			if m.setState(msg.Message, core.SendFailed) {
				m = m.fail(msg.Err)
			}
		} else {
			cmds = append(cmds, m.tick(echoTimeout, func(time.Time) tea.Msg { return echoTimeoutMsg{msg.Message} }))
		}
		if len(m.outbox) > 0 {
			cmds = append(cmds, m.act.Send(m.outbox[0]))
		}
		m.refresh()
		return m, tea.Batch(cmds...)
	case echoTimeoutMsg:
		// Only a message still Sending is affected: once its echo arrives,
		// the local copy is gone.
		if m.setState(msg.msg, core.SendFailed) {
			m = m.fail(errNoEcho)
			m.refresh()
		}
	case SnapshotMsg:
		m.me = cleanUser(msg.Me)
		for _, t := range msg.Threads {
			m.upsert(t)
		}
		m.refresh()
	case HistoryMsg:
		st, ok := m.threads[msg.Thread]
		if !ok {
			return m, nil
		}
		st.loading = false
		if msg.Err != nil {
			m.refresh()
			return m.fail(msg.Err), nil
		}
		msgs, dropped := mergePage(st.Messages, cleanThread(core.Thread{Messages: msg.Messages}).Messages)
		st.Messages = msgs
		st.more = msg.More || dropped
		st.fetched = st.fetched || msg.Before == ""
		m.refresh()
		// A connection while older messages loaded left the newest page stale.
		if id, ok := m.chat.Thread(); ok && id == msg.Thread && !st.fetched {
			return m, m.open(id)
		}
	case ErrorMsg:
		return m.fail(msg.Err), nil
	case restoreMsg:
		m.updateMessage(msg.prev.Thread, msg.prev.ID, func(o *core.Message) { *o = msg.prev })
		m.refresh()
		return m.fail(msg.err), nil
	case reactFailedMsg:
		m.setReaction(msg.thread, msg.msg, m.me.ID, msg.prev)
		m.refresh()
		return m.fail(msg.err), nil
	case muteFailedMsg:
		m.setMuted(msg.thread, msg.prev)
		return m.fail(msg.err), nil
	case acceptedMsg:
		m.accepting = 0
		if msg.err != nil {
			return m.fail(msg.err), nil
		}
		m.setRequest(msg.thread, false)
	case searchDueMsg:
		if m.newDM && msg.gen == m.searchGen {
			return m, m.act.SearchUsers(m.search.Query())
		}
	case SearchMsg:
		found := make([]core.User, len(msg.Users))
		for i, u := range msg.Users {
			found[i] = cleanUser(u)
		}
		var errText string
		if msg.Err != nil {
			errText = errorText(msg.Err)
		}
		m.search = m.search.SetResults(msg.Query, found, errText)
	case DMStartedMsg:
		m.opening = ""
		if msg.Err != nil {
			return m.fail(msg.Err), nil
		}
		return m, m.openDM(msg.Thread)

	case core.StatusChanged:
		m.status = msg.Status
		if msg.Status == core.Connected {
			return m, m.gapFill()
		}
	case core.AuthFailed:
		m.authErr = msg.Err
	case core.ThreadUpdated:
		t := msg.Thread
		m.keepState(&t)
		m.upsert(t)
		m.refresh()
	case core.ThreadMuted:
		m.setMuted(msg.Thread, msg.Muted)
	case core.ThreadRequest:
		m.setRequest(msg.Thread, msg.Request)
	case core.ThreadRead:
		if st, ok := m.threads[msg.Thread]; ok {
			st.Unread = false
			m.refresh()
		}
	case core.ReadReceipt:
		if st, ok := m.threads[msg.Thread]; ok {
			st.ReadUpTo = mergeReads(st.ReadUpTo, map[core.UserID]time.Time{msg.User: msg.UpTo})
			m.refresh()
		}
	case core.MessageAdded:
		seen := m.has(msg.Message.Thread, msg.Message.ID)
		m.addMessage(msg.Message)
		m.refresh()
		if !seen {
			return m, m.notify(msg.Message)
		}
	case core.ReactionAdded:
		r := msg.Reaction
		r.Emoji = cleanLine(r.Emoji)
		m.setReaction(msg.Thread, msg.Message, r.User, r)
		m.refresh()
	case core.MessageEdited:
		m.updateMessage(msg.Thread, msg.Message, func(o *core.Message) {
			if !o.Unsent && !msg.At.Before(o.EditedAt) {
				o.Text, o.EditedAt = clean(msg.Text), msg.At
			}
		})
		m.refresh()
	case core.MessageUnsent:
		m.updateMessage(msg.Thread, msg.Message, unsend)
		m.refresh()
	case core.ReactionRemoved:
		m.setReaction(msg.Thread, msg.Message, msg.User, core.Reaction{})
		m.refresh()
	case core.Typing:
		st, ok := m.threads[msg.Thread]
		if !ok {
			return m, nil
		}
		delete(st.typing, msg.User)
		var cmd tea.Cmd
		if msg.Active {
			m.typingStarts++
			if st.typing == nil {
				st.typing = make(map[core.UserID]int)
			}
			st.typing[msg.User] = m.typingStarts
			expired := typingShownMsg{msg.Thread, msg.User, m.typingStarts}
			cmd = m.tick(typingShown, func(time.Time) tea.Msg { return expired })
		}
		m.refresh()
		return m, cmd
	case typingShownMsg:
		if st, ok := m.threads[msg.thread]; ok && st.typing[msg.user] == msg.gen {
			delete(st.typing, msg.user)
			m.refresh()
		}
	case typingIdleMsg:
		if msg.gen == m.edits {
			return m, m.stopTyping()
		}
	}
	return m, nil
}

// paste puts pasted text in the composer when it has focus and nothing is
// open over it, as typing would. Bubble Tea sends a bracketed paste as one
// PasteMsg, not as key presses. Elsewhere a paste is ignored, except that it
// cancels a pending unsend like any key but y.
func (m Model) paste(p tea.PasteMsg) (tea.Model, tea.Cmd) {
	m.errText = ""
	m.unsendTo = core.Message{}
	if m.newDM {
		var res overlay.SearchResult
		m.search, res = m.search.Paste(p.Content)
		if res == overlay.SearchChanged {
			return m, m.searchSoon()
		}
		return m, nil
	}
	if m.help || m.reactTo.ID != "" || m.members != 0 {
		return m, nil
	}
	if m.filtering {
		m.setFilter(m.filter + overlay.OneLine(p.Content))
	}
	if m.focus != paneComposer {
		return m, nil
	}
	// Terminals send line breaks as \r or \r\n; the text box turns each \r
	// and \n into a new line, so a \r\n would make two.
	p.Content = strings.ReplaceAll(p.Content, "\r\n", "\n")
	return m, m.compose(p)
}

func (m Model) key(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	s := k.String()
	if s == "ctrl+c" {
		return m, tea.Quit
	}
	m.errText = ""
	if m.help {
		if s == "esc" || s == "?" {
			m.help = false
		}
		return m, nil
	}
	if m.newDM {
		return m.searchKey(k)
	}
	if m.reactTo.ID != "" {
		p, picked, done := m.picker.Update(k)
		m.picker = p
		if !done {
			return m, nil
		}
		target := m.reactTo
		m.reactTo = core.Message{}
		if picked == "" {
			return m, nil
		}
		return m, m.react(target, picked)
	}
	if target := m.unsendTo; target.ID != "" {
		m.unsendTo = core.Message{}
		if s == "y" {
			return m, m.change(target, unsend, m.act.Unsend(target.Thread, target.ID))
		}
		return m, nil
	}
	if m.members != 0 {
		m.membersKey(s)
		return m, nil
	}
	if m.filtering && m.filterKey(k) {
		return m, nil
	}
	openID, open := m.chat.Thread()
	switch {
	case m.focus == paneComposer && m.composer.Suggesting() && (s == "tab" || s == "esc"):
		// Picks or closes an emoji suggestion; handled below.
	case s == "ctrl+n":
		m.endFilter()
		m.newDM, m.search = true, overlay.Search{}
		return m, nil
	case s == "tab" || s == "shift+tab":
		order := []pane{paneThreads, paneChat}
		if open && !m.isRequest(openID) {
			order = append(order, paneComposer)
		}
		step := 1
		if s == "shift+tab" {
			step = len(order) - 1
		}
		return m, m.setFocus(order[(slices.Index(order, m.focus)+step)%len(order)])
	case s == "esc" && (m.reply.ID != "" || m.editing.ID != ""):
		m.setReply(core.Quote{})
		return m, nil
	case s == "esc" && m.focus == paneThreads && m.requests:
		m.showRequests(false)
		return m, nil
	case s == "esc":
		return m, m.setFocus(paneThreads)
	case s == "?" && m.focus != paneComposer:
		m.help = true
		return m, nil
	}

	var cmd tea.Cmd
	switch m.focus {
	case paneThreads:
		if s == "enter" {
			if id, ok := m.list.Selected(); ok {
				return m, m.enter(id)
			}
			return m, nil
		}
		if s == "/" {
			m.filtering = true
			m.refresh()
			return m, nil
		}
		if s == "M" {
			m.members, _ = m.list.Selected()
			m.membersTop = 0
			return m, nil
		}
		if s == "R" {
			m.showRequests(!m.requests)
			return m, nil
		}
		if s == "a" {
			if id, ok := m.list.Selected(); ok {
				return m, m.accept(id)
			}
			return m, nil
		}
		if s == "m" {
			if id, ok := m.list.Selected(); ok {
				return m, m.mute(id)
			}
			return m, nil
		}
		m.list, cmd = m.list.Update(k)
	case paneChat:
		id, ok := m.chat.Thread()
		switch {
		case ok && s == "pgup" && m.chat.AtTop():
			return m, m.loadOlder(id)
		case ok && s == "M":
			m.members, m.membersTop = id, 0
			return m, nil
		case ok && s == "a":
			return m, m.accept(id)
		case ok && m.isRequest(id) && slices.Contains([]string{"r", "e", "E", "d"}, s):
			return m, nil // each would answer the sender
		case ok && s == "r":
			return m, m.replyOrRetry(id)
		case ok && s == "e":
			if sel, ok := m.chat.Selected(); ok && sel.State == core.Sent && !sel.Unsent {
				m.reactTo = sel
				m.picker = overlay.NewPicker(ownReaction(sel, m.me.ID).Emoji)
			}
			return m, nil
		case ok && s == "E":
			if sel, ok := m.chat.Selected(); ok && m.own(sel) && sel.Text != "" && sel.Label == "" {
				return m, m.edit(sel)
			}
			return m, nil
		case ok && s == "d":
			if sel, ok := m.chat.Selected(); ok && m.own(sel) {
				m.unsendTo = sel
			}
			return m, nil
		}
		m.chat, cmd = m.chat.Update(k)
	case paneComposer:
		return m, m.compose(k)
	}
	return m, cmd
}

// membersKey handles a key while the member list is open.
func (m *Model) membersKey(s string) {
	last := overlay.MembersTop(len(m.threads[m.members].Members), m.height-1)
	switch s {
	case "esc", "M":
		m.members = 0
	case "up", "k":
		m.membersTop = max(m.membersTop-1, 0)
	case "down", "j":
		m.membersTop = min(m.membersTop+1, last)
	}
}

// filterKey handles a key while the user types a filter. It reports false
// for one that does the same as without a filter, such as Enter.
func (m *Model) filterKey(k tea.KeyPressMsg) bool {
	switch s := k.String(); s {
	case "esc":
		m.endFilter()
	case "backspace":
		r := []rune(m.filter)
		if len(r) == 0 {
			m.endFilter()
			return true
		}
		m.setFilter(string(r[:len(r)-1]))
	default:
		if k.Text == "" {
			return false
		}
		m.setFilter(m.filter + k.Text)
	}
	return true
}

// setFilter limits the thread list to the threads that match filter, with
// the cursor on the newest.
func (m *Model) setFilter(filter string) {
	m.filter = filter
	m.refresh()
	m.list.Top()
}

// endFilter shows every thread again, with the cursor on the same one.
func (m *Model) endFilter() {
	if m.filtering {
		m.filtering, m.filter = false, ""
		m.refresh()
	}
}

// matches reports whether t's title or one of its members' names contains
// filter, in any case.
func matches(t core.Thread, filter string) bool {
	filter = strings.ToLower(strings.TrimSpace(filter))
	has := func(s string) bool { return strings.Contains(strings.ToLower(s), filter) }
	return has(t.Title) || slices.ContainsFunc(t.Members, func(u core.User) bool { return has(u.Name) || has(u.Username) })
}

func (m Model) searchKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	var res overlay.SearchResult
	m.search, res = m.search.Update(k)
	switch res {
	case overlay.SearchChanged:
		return m, m.searchSoon()
	case overlay.SearchPicked:
		u, _ := m.search.Picked()
		m.newDM = false
		m.opening = cmp.Or(u.Name, u.Username)
		return m, m.act.StartDM(u)
	case overlay.SearchClosed:
		m.newDM = false
	}
	return m, nil
}

// searchSoon searches for the new message box's query searchDelay from now,
// unless it changes again first.
func (m *Model) searchSoon() tea.Cmd {
	m.searchGen++
	if m.search.Query() == "" {
		return nil
	}
	gen := m.searchGen
	return m.tick(searchDelay, func(time.Time) tea.Msg { return searchDueMsg{gen} })
}

// enter opens thread id and moves to the composer, or to the messages if
// it's a request, which can't be answered yet.
func (m *Model) enter(id core.ThreadID) tea.Cmd {
	var stop tea.Cmd
	if cur, _ := m.chat.Thread(); cur != id {
		m.setReply(core.Quote{})
		stop = m.stopTyping()
	}
	to := paneComposer
	if m.isRequest(id) {
		to = paneChat
	}
	return tea.Batch(stop, m.open(id), m.setFocus(to))
}

// openDM shows and enters a thread StartDM returned. A new DM's empty thread
// lives only here until its first message's echo brings the real one.
func (m *Model) openDM(t core.Thread) tea.Cmd {
	m.keepState(&t)
	m.upsert(t)
	m.requests = t.Request
	m.refresh()
	m.list.Select(t.ID)
	return m.enter(t.ID)
}

// compose passes a key or a paste to the composer, then fits the layout to
// its height and tells the thread the user is typing if the text changed.
func (m *Model) compose(msg tea.Msg) tea.Cmd {
	h, text := m.composer.Height(), m.composer.Value()
	var cmd tea.Cmd
	m.composer, cmd = m.composer.Update(msg)
	if m.composer.Height() != h {
		m.layout()
	}
	if m.composer.Value() != text {
		cmd = tea.Batch(cmd, m.typed())
	}
	return cmd
}

// typed tells the open thread the user is typing after an edit: a start at
// most every typingRefresh, and a stop once the text is blank (cleared or
// sent) or typingIdle after the last edit.
func (m *Model) typed() tea.Cmd {
	id, ok := m.chat.Thread()
	if !ok || strings.TrimSpace(m.composer.Value()) == "" {
		return m.stopTyping()
	}
	m.edits++
	edit := m.edits
	cmds := []tea.Cmd{m.tick(typingIdle, func(time.Time) tea.Msg { return typingIdleMsg{edit} })}
	if now := m.now(); m.typingTo != id || now.Sub(m.typingAt) >= typingRefresh {
		m.typingTo, m.typingAt = id, now
		cmds = append(cmds, m.act.Typing(id, true))
	}
	return tea.Batch(cmds...)
}

// stopTyping tells the thread told the user is typing that they stopped.
func (m *Model) stopTyping() tea.Cmd {
	if m.typingTo == 0 {
		return nil
	}
	id := m.typingTo
	m.typingTo = 0
	return m.act.Typing(id, false)
}

func (m *Model) setFocus(p pane) tea.Cmd {
	m.focus = p
	if p != paneThreads {
		m.endFilter()
	}
	m.chat.SetFocused(p == paneChat)
	if p == paneComposer {
		return m.composer.Focus()
	}
	if m.composer.Suggesting() {
		defer m.layout()
	}
	m.composer.Blur()
	return nil
}

// open shows a thread, loading its newest messages the first time.
func (m *Model) open(id core.ThreadID) tea.Cmd {
	st := m.threads[id]
	var cmd tea.Cmd
	if !st.fetched && !st.loading {
		st.loading = true
		cmd = m.act.History(id, "", historyPage)
	}
	m.chat.Show(st.Thread, m.me, st.Messages, st.more, st.loading, st.typers())
	return cmd
}

// gapFill reloads the open thread's newest messages, and marks every other
// thread's stale, after a connection: a resync can skip live events. A thread
// loading older messages reloads once they arrive.
func (m *Model) gapFill() tea.Cmd {
	for _, st := range m.threads {
		st.fetched = false
	}
	if id, ok := m.chat.Thread(); ok {
		return m.open(id)
	}
	return nil
}

func (m *Model) loadOlder(id core.ThreadID) tea.Cmd {
	st := m.threads[id]
	if !st.more || st.loading || len(st.Messages) == 0 {
		return nil
	}
	st.loading = true
	m.refresh()
	return m.act.History(id, st.Messages[0].ID, historyPage)
}

// onScreen reports whether thread id is open and on screen in a focused
// terminal.
func (m *Model) onScreen(id core.ThreadID) bool {
	open, ok := m.chat.Thread()
	return ok && open == id && !m.blurred && !m.help && m.width >= minWidth && m.height >= minHeight
}

// markRead marks the open thread read up to its newest message if it's
// unread and on screen in a focused terminal. A request stays unread until
// it's accepted: its sender mustn't learn that the user saw it.
func (m *Model) markRead() tea.Cmd {
	id, ok := m.chat.Thread()
	if !ok || !m.onScreen(id) || !m.threads[id].Unread || m.isRequest(id) {
		return nil
	}
	msgs := m.threads[id].Messages
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].State == core.Sent { // local copies have no server ID yet
			m.threads[id].Unread = false
			m.refresh()
			return m.act.MarkRead(msgs[i])
		}
	}
	return nil // until the thread's messages load
}

// enqueue adds local messages to the outbox, and sends the first if nothing
// was being sent.
func (m *Model) enqueue(msgs ...core.Message) tea.Cmd {
	idle := len(m.outbox) == 0
	m.outbox = append(m.outbox, msgs...)
	if !idle || len(m.outbox) == 0 {
		return nil
	}
	return m.act.Send(m.outbox[0])
}

// replyOrRetry acts on the selected message: a failed one is sent again,
// with the rest of the thread's failed messages; a sent one becomes the
// message the composer replies to.
func (m *Model) replyOrRetry(id core.ThreadID) tea.Cmd {
	sel, ok := m.chat.Selected()
	switch {
	case !ok:
		return nil
	case sel.State == core.SendFailed:
		return m.retry(id)
	case sel.State == core.Sent && !sel.Unsent:
		m.setReply(core.Quote{ID: sel.ID, Sender: sel.Sender, Text: sel.Text, Label: sel.Label, ContentType: sel.ContentType})
		return m.setFocus(paneComposer)
	}
	return nil // still sending: it has no ID to reply to yet
}

// react sets the user's reaction to msg to picked, or clears it if it is
// picked already, showing the change before the service confirms it.
func (m *Model) react(msg core.Message, picked string) tea.Cmd {
	prev := ownReaction(msg, m.me.ID)
	next := core.Reaction{User: m.me.ID, Emoji: picked}
	cmd := m.act.React(msg.Thread, msg.ID, picked, false)
	if prev.Emoji != "" && emoji.Same(prev.Emoji, picked) {
		next = core.Reaction{}
		cmd = m.act.React(msg.Thread, msg.ID, prev.Emoji, true) // named as Instagram stored it
	}
	m.setReaction(msg.Thread, msg.ID, m.me.ID, next)
	m.refresh()
	return func() tea.Msg {
		if e, ok := cmd().(ErrorMsg); ok {
			return reactFailedMsg{thread: msg.Thread, msg: msg.ID, prev: prev, err: e.Err}
		}
		return nil
	}
}

// mute toggles whether thread is muted, showing the change before the
// service confirms it.
func (m *Model) mute(thread core.ThreadID) tea.Cmd {
	st, ok := m.threads[thread]
	if !ok {
		return nil
	}
	prev := st.Muted
	m.setMuted(thread, !prev)
	cmd := m.act.Mute(thread, !prev)
	return func() tea.Msg {
		if e, ok := cmd().(ErrorMsg); ok {
			return muteFailedMsg{thread: thread, prev: prev, err: e.Err}
		}
		return nil
	}
}

func (m *Model) setMuted(thread core.ThreadID, muted bool) {
	if st, ok := m.threads[thread]; ok {
		st.Muted = muted
		m.refresh()
	}
}

// keepState gives t, a thread from an event or StartDM, what those don't
// know: only a snapshot, ThreadMuted or ThreadRequest changes it.
func (m *Model) keepState(t *core.Thread) {
	if st, ok := m.threads[t.ID]; ok {
		t.Muted, t.Request = st.Muted, st.Request
	}
}

func (m *Model) isRequest(id core.ThreadID) bool {
	st, ok := m.threads[id]
	return ok && st.Request
}

// accept accepts a message request. Unlike mute, it shows nothing until the
// service confirms: accepting marks the thread read, which can't be undone.
func (m *Model) accept(thread core.ThreadID) tea.Cmd {
	if !m.isRequest(thread) || m.accepting != 0 {
		return nil
	}
	m.accepting = thread
	cmd := m.act.AcceptRequest(thread)
	return func() tea.Msg {
		if e, ok := cmd().(ErrorMsg); ok {
			return acceptedMsg{thread: thread, err: e.Err}
		}
		return acceptedMsg{thread: thread}
	}
}

// setRequest records whether thread is a request. The list follows the open
// thread to the inbox when it's accepted.
func (m *Model) setRequest(thread core.ThreadID, request bool) {
	st, ok := m.threads[thread]
	if !ok || st.Request == request {
		return
	}
	st.Request = request
	if open, _ := m.chat.Thread(); open == thread && !request && m.requests {
		m.showRequests(false)
		return
	}
	m.refresh()
}

// showRequests switches the list between the message requests, if there are
// any, and the inbox, with the cursor on the open thread if it's there.
func (m *Model) showRequests(requests bool) {
	was := m.requests
	m.requests = requests
	m.refresh()
	if m.requests == was {
		return // there are none to show
	}
	m.list.Top()
	if id, ok := m.chat.Thread(); ok {
		m.list.Select(id)
	}
}

// ownReaction is user's reaction to msg, with no Emoji if there is none.
func ownReaction(msg core.Message, user core.UserID) core.Reaction {
	if i := slices.IndexFunc(msg.Reactions, func(r core.Reaction) bool { return r.User == user }); i >= 0 {
		return msg.Reactions[i]
	}
	return core.Reaction{}
}

// setReaction replaces user's reaction to a loaded message with r, or
// removes it if r has no Emoji.
func (m *Model) setReaction(thread core.ThreadID, msg core.MessageID, user core.UserID, r core.Reaction) {
	m.updateMessage(thread, msg, func(o *core.Message) {
		rs := slices.DeleteFunc(slices.Clone(o.Reactions), func(o core.Reaction) bool { return o.User == user })
		if r.Emoji != "" {
			rs = append(rs, r)
		}
		o.Reactions = rs
	})
}

func (m *Model) updateMessage(thread core.ThreadID, msg core.MessageID, f func(*core.Message)) {
	st, ok := m.threads[thread]
	if !ok {
		return
	}
	if i := slices.IndexFunc(st.Messages, func(o core.Message) bool { return o.ID == msg }); i >= 0 {
		f(&st.Messages[i])
	}
}

// own reports whether msg is one of the user's that they can edit or unsend.
func (m Model) own(msg core.Message) bool {
	return msg.Sender == m.me.ID && msg.State == core.Sent && !msg.Unsent
}

// unsend clears a message the way taking it back does.
func unsend(o *core.Message) {
	o.Text, o.Label, o.ContentType, o.Forwarded, o.Reactions, o.Unsent = "", "", "", false, nil, true
}

// change applies f to msg, showing the change before the service confirms
// it, and puts msg back if cmd, the call that makes it, fails.
func (m *Model) change(msg core.Message, f func(*core.Message), cmd tea.Cmd) tea.Cmd {
	m.updateMessage(msg.Thread, msg.ID, f)
	m.refresh()
	return func() tea.Msg {
		if e, ok := cmd().(ErrorMsg); ok {
			return restoreMsg{prev: msg, err: e.Err}
		}
		return nil
	}
}

// edit loads msg's text into the composer to be changed.
// shortcut: replaces any draft in the composer; keep it aside if users mind.
func (m *Model) edit(msg core.Message) tea.Cmd {
	m.setReply(core.Quote{})
	m.editing = msg
	m.composer.SetValue(msg.Text)
	m.composer.SetNote("✎ Editing")
	m.layout()
	return m.setFocus(paneComposer)
}

// setReply sets the message the composer replies to, ending any edit, and
// resizes the composer to show it.
func (m *Model) setReply(q core.Quote) {
	if m.editing.ID != "" {
		m.editing = core.Message{}
		m.composer.SetValue("")
	}
	m.reply = q
	note := ""
	if id, ok := m.chat.Thread(); ok && q.ID != "" {
		st := m.threads[id]
		note = "↪ Replying to " + chat.QuoteText(st.Thread, m.me, st.Messages, q)
	}
	m.composer.SetNote(note)
	m.layout()
}

// retry sends a thread's failed messages again, oldest first, with the same
// OTIDs.
func (m *Model) retry(id core.ThreadID) tea.Cmd {
	var failed []core.Message
	for _, msg := range m.threads[id].Messages {
		if msg.State == core.SendFailed {
			m.setState(msg, core.Sending)
			msg.State = core.Sending
			failed = append(failed, msg)
		}
	}
	m.refresh()
	return m.enqueue(failed...)
}

// setState sets the state of local message msg, and reports whether it
// changed. It doesn't once the echo has replaced msg.
func (m *Model) setState(msg core.Message, state core.SendState) bool {
	st, ok := m.threads[msg.Thread]
	if !ok {
		return false
	}
	i := slices.IndexFunc(st.Messages, func(o core.Message) bool { return o.ID == msg.ID && o.State != core.Sent })
	if i < 0 || st.Messages[i].State == state {
		return false
	}
	st.Messages[i].State = state
	return true
}

func (m Model) fail(err error) Model {
	m.errText = errorText(err)
	return m
}

func errorText(err error) string {
	if errors.Is(err, core.ErrRateLimited) {
		return "Instagram is rate-limiting this account; wait a while before retrying."
	}
	return clean(err.Error())
}

// upsert stores a thread's details, merging any messages it carries.
func (m *Model) upsert(t core.Thread) {
	t = cleanThread(t)
	st, ok := m.threads[t.ID]
	if !ok {
		t.ReadUpTo = mergeReads(nil, t.ReadUpTo)
		m.threads[t.ID] = &threadState{Thread: t, more: true}
		return
	}
	msgs, dropped := mergePage(st.Messages, t.Messages)
	t.ReadUpTo = mergeReads(st.ReadUpTo, t.ReadUpTo)
	st.Thread = t
	st.Messages = msgs
	st.more = st.more || dropped
}

// notifyMaxAge is the oldest message that notifies. Older ones come in the
// catch-up after connecting, which the unread markers already show.
const notifyMaxAge = time.Minute

// notify returns a desktop notification for msg, just added, if it's
// someone else's, recent, and its thread is neither muted, a request nor on
// screen.
func (m *Model) notify(msg core.Message) tea.Cmd {
	st := m.threads[msg.Thread]
	if st.Muted || st.Request || msg.Sender == m.me.ID || !chat.Visible(msg) || m.now().Sub(msg.At) > notifyMaxAge || m.onScreen(msg.Thread) {
		return nil
	}
	title := st.Title
	if i := slices.IndexFunc(st.Members, func(u core.User) bool { return u.ID == msg.Sender }); i >= 0 && st.IsGroup {
		title = cmp.Or(st.Members[i].Name, st.Members[i].Username) + " · " + st.Title
	}
	return m.act.Notify(title, cleanLine(chat.Body(cleanMessage(msg))))
}

func (m *Model) has(thread core.ThreadID, id core.MessageID) bool {
	st, ok := m.threads[thread]
	return ok && slices.ContainsFunc(st.Messages, func(o core.Message) bool { return o.ID == id })
}

func (m *Model) addMessage(msg core.Message) {
	msg = cleanMessage(msg)
	st, ok := m.threads[msg.Thread]
	if !ok {
		// Backends send ThreadUpdated first; this only guards against one
		// that doesn't.
		st = &threadState{Thread: core.Thread{ID: msg.Thread}, more: true}
		m.threads[msg.Thread] = st
	}
	st.Messages = merge(st.Messages, []core.Message{msg})
	delete(st.typing, msg.Sender) // their message ends their typing
	if msg.At.After(st.LastActivity) {
		st.LastActivity = msg.At
	}
	if msg.Sender != m.me.ID {
		st.Unread = true // until markRead sees the user can read it
	}
}

// refresh redraws the thread list and the open thread from m.threads.
func (m *Model) refresh() {
	var inbox, requests []*threadState
	for _, st := range m.threads {
		if st.Request {
			requests = append(requests, st)
		} else {
			inbox = append(inbox, st)
		}
	}
	m.requests = m.requests && len(requests) > 0
	states, header := inbox, ""
	switch {
	case m.requests:
		states, header = requests, fmt.Sprintf("Message requests (%d) · R back", len(requests))
	case len(requests) > 0:
		header = fmt.Sprintf("Requests (%d) · R show", len(requests))
	}
	if m.filtering {
		states = slices.DeleteFunc(states, func(st *threadState) bool { return !matches(st.Thread, m.filter) })
		header = "/" + ansi.TruncateLeft(m.filter, max(ansi.StringWidth(m.filter)-(m.listWidth()-5), 0), "…") + "█"
	}
	slices.SortFunc(states, func(a, b *threadState) int {
		return cmp.Or(b.LastActivity.Compare(a.LastActivity), cmp.Compare(a.ID, b.ID))
	})
	items := make([]threadlist.Item, len(states))
	for i, st := range states {
		items[i] = threadlist.Item{Thread: st.Thread, Preview: m.preview(st.Messages)}
	}
	m.list.SetHeader(header)
	m.list.SetItems(items)
	if id, ok := m.chat.Thread(); ok {
		st := m.threads[id]
		m.chat.Show(st.Thread, m.me, st.Messages, st.more, st.loading, st.typers())
	}
}

func (m Model) preview(msgs []core.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if !chat.Visible(msgs[i]) {
			continue
		}
		if msgs[i].Sender == m.me.ID {
			return "You: " + chat.Body(msgs[i])
		}
		return chat.Body(msgs[i])
	}
	return ""
}

// mergeReads returns a new map of read watermarks with the later of have's
// and add's for each member: receipts can arrive late or twice.
func mergeReads(have, add map[core.UserID]time.Time) map[core.UserID]time.Time {
	out := maps.Clone(have)
	if out == nil {
		out = make(map[core.UserID]time.Time, len(add))
	}
	for u, t := range add {
		if t.After(out[u]) {
			out[u] = t
		}
	}
	return out
}

// merge adds msgs to have, replacing ones with the same ID, and keeps the
// result sorted by time. Applying the same messages twice changes nothing.
// An echo replaces the local copy with its OTID. A local copy never replaces
// one in have, whose send state the UI tracks, and is dropped once its echo
// is in: a cached copy can be read before the echo is stored.
func merge(have, msgs []core.Message) []core.Message {
	if len(msgs) == 0 {
		return have
	}
	out := slices.Clone(have)
	for _, msg := range msgs {
		if msg.State != core.Sent {
			if slices.ContainsFunc(out, func(o core.Message) bool {
				return o.ID == msg.ID || (o.State == core.Sent && o.OTID == msg.OTID)
			}) {
				continue
			}
		} else if msg.OTID != "" {
			out = slices.DeleteFunc(out, func(o core.Message) bool { return o.State != core.Sent && o.OTID == msg.OTID })
		}
		if i := slices.IndexFunc(out, func(o core.Message) bool { return o.ID == msg.ID }); i >= 0 {
			out[i] = msg
		} else {
			out = append(out, msg)
		}
	}
	slices.SortStableFunc(out, func(a, b core.Message) int { return a.At.Compare(b.At) })
	return out
}

// mergePage merges page, consecutive messages from the server, into have.
// If page doesn't reach back to a message in have, messages may be missing
// between them, so the sent ones in have older than page are dropped, as the
// store does; paging back loads them again. It reports whether any were
// dropped.
func mergePage(have, page []core.Message) ([]core.Message, bool) {
	if len(page) == 0 {
		return have, false
	}
	oldest := slices.MinFunc(page, func(a, b core.Message) int { return a.At.Compare(b.At) })
	if slices.ContainsFunc(have, func(m core.Message) bool { return m.ID == oldest.ID }) {
		return merge(have, page), false
	}
	// Compare as the store does, to the millisecond, so both drop the same ones.
	kept := slices.DeleteFunc(slices.Clone(have), func(m core.Message) bool {
		return m.State == core.Sent &&
			cmp.Or(cmp.Compare(m.At.UnixMilli(), oldest.At.UnixMilli()), cmp.Compare(m.ID, oldest.ID)) < 0
	})
	return merge(kept, page), len(kept) < len(have)
}

// layout sizes the components to the terminal. Each pane has a 1-cell
// border; the bottom line is the status bar.
func (m *Model) layout() {
	if m.width < minWidth || m.height < minHeight {
		return
	}
	lw, rw, h := m.listWidth(), m.width-m.listWidth(), m.height-1
	m.list.SetSize(lw-2, h-2)
	m.chat.SetSize(rw-2, h-m.composerHeight()-2)
	m.composer.SetWidth(rw - 2)
}

func (m Model) listWidth() int      { return min(max(m.width/3, 24), 40) }
func (m Model) composerHeight() int { return m.composer.Height() + 2 }

// View draws the screen.
func (m Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.WindowTitle = "meow"
	v.ReportFocus = true
	return v
}

func (m Model) render() string {
	if m.width < minWidth || m.height < minHeight {
		return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center,
			"Terminal too small: need 60×15")
	}
	lw, rw, h := m.listWidth(), m.width-m.listWidth(), m.height-1
	style := func(p pane) lipgloss.Style {
		if m.focus == p {
			return theme.FocusedPane
		}
		return theme.Pane
	}
	right := lipgloss.JoinVertical(lipgloss.Left,
		style(paneChat).Width(rw).Height(h-m.composerHeight()).Render(m.chat.View()),
		style(paneComposer).Width(rw).Height(m.composerHeight()).Render(m.composer.View()),
	)
	body := lipgloss.JoinHorizontal(lipgloss.Top, style(paneThreads).Width(lw).Height(h).Render(m.list.View()), right)
	if m.help {
		body = overlay.Center(body, overlay.Help(h), m.width, h)
	}
	if m.reactTo.ID != "" {
		body = overlay.Center(body, m.picker.View(), m.width, h)
	}
	if m.members != 0 {
		body = overlay.Center(body, overlay.Members(m.threads[m.members].Members, m.me, m.membersTop, h), m.width, h)
	}
	if m.newDM {
		body = overlay.Center(body, m.search.View(), m.width, h)
	}
	return body + "\n" + m.statusBar()
}

func (m Model) statusBar() string {
	if m.authErr != nil {
		return theme.Banner.Width(m.width).Render(ansi.Truncate(" "+authMessage(m.authErr), m.width, "…"))
	}
	left := map[core.Status]string{
		core.Connecting:   theme.Dim.Render("○ connecting…"),
		core.Connected:    lipgloss.NewStyle().Foreground(theme.OK).Render("● connected"),
		core.Reconnecting: lipgloss.NewStyle().Foreground(theme.Warn).Render("◌ reconnecting…"),
	}[m.status]
	if m.me.Username != "" {
		left += theme.Dim.Render(" · @" + m.me.Username)
	}
	if m.unsendTo.ID != "" {
		left += "  " + lipgloss.NewStyle().Foreground(theme.Warn).Render("Unsend this message for everyone? y/n")
	} else if m.errText != "" {
		left += "  " + lipgloss.NewStyle().Foreground(theme.Error).Render("! "+m.errText)
	} else if m.opening != "" {
		left += "  " + theme.Dim.Render("opening "+m.opening+"…")
	} else if m.accepting != 0 {
		left += "  " + theme.Dim.Render("accepting…")
	} else if id, ok := m.chat.Thread(); ok && m.isRequest(id) {
		left += "  " + theme.Dim.Render("message request · a accept")
	}
	right := theme.Dim.Render("? help · ctrl+c quit")
	left = ansi.Truncate(left, max(m.width-lipgloss.Width(right)-1, 0), "…")
	gap := strings.Repeat(" ", max(m.width-lipgloss.Width(left)-lipgloss.Width(right), 1))
	return left + gap + right
}

// authMessage is the banner text for an AuthFailed error.
func authMessage(err error) string {
	switch {
	case errors.Is(err, core.ErrVerificationRequired):
		return "Instagram wants to verify this login. Complete the check in the app or website, then run `meow login`."
	case errors.Is(err, core.ErrConsentRequired):
		return "Accept Instagram's pending terms, then retry."
	case errors.Is(err, core.ErrAccountSuspended):
		return "This account is suspended."
	default:
		return "Session expired. Run `meow login`."
	}
}

// clean strips control characters, which could inject terminal escape
// sequences, from text that came from the network. Newlines stay; tabs
// become spaces.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t':
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, s)
}

// cleanLine is clean for one-line fields such as names.
func cleanLine(s string) string { return strings.ReplaceAll(clean(s), "\n", " ") }

func cleanUser(u core.User) core.User {
	u.Username, u.Name = cleanLine(u.Username), cleanLine(u.Name)
	return u
}

func cleanMessage(msg core.Message) core.Message {
	msg.Text, msg.Label, msg.ContentType = clean(msg.Text), cleanLine(msg.Label), cleanLine(msg.ContentType)
	q := &msg.ReplyTo
	q.Text, q.Label, q.ContentType = clean(q.Text), cleanLine(q.Label), cleanLine(q.ContentType)
	msg.Reactions = slices.Clone(msg.Reactions)
	for i := range msg.Reactions {
		msg.Reactions[i].Emoji = cleanLine(msg.Reactions[i].Emoji)
	}
	return msg
}

func cleanThread(t core.Thread) core.Thread {
	t.Title = cleanLine(t.Title)
	t.Members = slices.Clone(t.Members)
	for i := range t.Members {
		t.Members[i] = cleanUser(t.Members[i])
	}
	t.Messages = slices.Clone(t.Messages)
	for i := range t.Messages {
		t.Messages[i] = cleanMessage(t.Messages[i])
	}
	return t
}
