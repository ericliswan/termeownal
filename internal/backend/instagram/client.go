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
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/mautrix-meta/pkg/instameow"
	"go.mau.fi/mautrix-meta/pkg/instameow/slidetypes"
	"go.mau.fi/mautrix-meta/pkg/messagix/cookies"
	"go.mau.fi/mautrix-meta/pkg/messagix/methods"
	"go.mau.fi/mautrix-meta/pkg/messagix/types"
	"go.mau.fi/util/exhttp"
	"go.mau.fi/util/jsontime"
	"go.mau.fi/util/variationselector"

	"termeownal/internal/core"
)

// queueSize is how many events wait for the app before the event handler
// blocks.
const queueSize = 64

var errClosed = errors.New("instagram: backend closed")

// upstream is the part of instameow.Client the backend uses, so tests can
// stand in for Instagram.
type upstream interface {
	LoadState(json.RawMessage) error
	HasSeqID() bool
	LoadIndex(context.Context) (*types.PolarisViewer, *slidetypes.Mailbox, error)
	ReloadIndex(context.Context) (bool, error)
	GetMailbox(context.Context) (*slidetypes.MailboxResponse, error)
	PaginateMailbox(context.Context, *slidetypes.PaginateMailboxRequest) (*slidetypes.PaginateMailboxResponse, error)
	GetOwnFBID() int64
	GetCookies() *cookies.Cookies
	GetThread(context.Context, *slidetypes.GetThreadInfoRequest) (*slidetypes.ThreadInfoResponse, error)
	FetchThreadID(context.Context, int64) (*instameow.ThreadIGIDs, error)
	SearchUsers(context.Context, string) (*slidetypes.SearchResponse, error)
	PaginateMessages(context.Context, *slidetypes.PaginateMessagesRequest) (*slidetypes.PaginateMessagesResponse, error)
	SendMessage(context.Context, *slidetypes.SendTextRequest) (*slidetypes.SendTextResponse, error)
	MarkRead(context.Context, *slidetypes.MarkReadRequest) (*slidetypes.MarkReadResponse, error)
	MarkReadValidation(context.Context, *slidetypes.MarkReadRequest) (*slidetypes.MarkReadValidationResponse, error)
	SetTyping(context.Context, string, bool) error
	SendReaction(context.Context, *slidetypes.CreateReactionRequest) (*slidetypes.SendReactionResponse, error)
	EditMessage(context.Context, *slidetypes.EditMessageRequest) (*slidetypes.EditMessageResponse, error)
	UnsendMessage(context.Context, *slidetypes.UnsendMessageRequest) (*slidetypes.UnsendMessageResponse, error)
	MuteThread(context.Context, *slidetypes.MuteThreadRequest) (*slidetypes.MuteThreadResponse, error)
	AcceptMessageRequest(context.Context, *slidetypes.AcceptMessageRequestRequest) (*slidetypes.AcceptMessageRequestResponse, error)
	Connect(context.Context)
	ForceReconnect()
	Disconnect()
}

var _ upstream = (*instameow.Client)(nil)

// Backend is the Instagram core.Backend.
type Backend struct {
	log       zerolog.Logger
	newClient func(instameow.ClientParams) upstream
	ids       idMap
	events    chan core.Event
	// refreshEvery is how long a connection lasts before a full refresh; 0
	// never refreshes. watch checks the wall clock from now every tick.
	refreshEvery time.Duration
	now          func() time.Time
	tick         time.Duration

	// ctx is cancelled by Close; wg tracks Connect and event handler calls
	// so Close can wait for them before closing events.
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu     sync.Mutex
	closed bool
	client upstream // nil until Restore
	// state is the client's saved configs, nil if it has none to resume
	// from; stateDirty means it changed since ExportAuth.
	state      json.RawMessage
	stateDirty bool
	// exported holds the cookies ExportAuth last returned.
	exported map[cookies.MetaCookieName]string
	// pending holds events from Snapshot, which can't send them itself;
	// Connect sends them first.
	pending []core.Event
	// resync is set when Instagram asks for a new snapshot, authErr once the
	// login stops working. stopConnect ends the running Connect.
	resync      bool
	authErr     error
	stopConnect context.CancelFunc
	// newDMs holds the keys of 1:1 threads Instagram said don't exist yet.
	newDMs map[core.ThreadID]bool
}

var _ core.Backend = (*Backend)(nil)

// New returns a Backend that logs to log and refreshes a connection after
// refreshEvery, or never if it's 0. Call Restore before using it.
func New(log zerolog.Logger, refreshEvery time.Duration) *Backend {
	ctx, cancel := context.WithCancel(context.Background())
	return &Backend{
		log:          log,
		newClient:    func(p instameow.ClientParams) upstream { return instameow.NewClient(p) },
		events:       make(chan core.Event, queueSize),
		refreshEvery: refreshEvery,
		// Round(0) drops the monotonic reading, which stops while a Mac
		// sleeps, so a wake shows as a jump.
		now:    func() time.Time { return time.Now().Round(0) },
		tick:   30 * time.Second,
		ctx:    ctx,
		cancel: cancel,
		newDMs: make(map[core.ThreadID]bool),
	}
}

// Restore builds the client from a saved session. It makes no network calls;
// Snapshot does, so the cache shows at once.
func (b *Backend) Restore(_ context.Context, s core.Session) error {
	var auth authData
	if json.Unmarshal(s.Auth, &auth) != nil {
		return fmt.Errorf("restore: unreadable login: %w", core.ErrSessionExpired)
	}
	c := &cookies.Cookies{Platform: types.Instagram}
	c.UpdateValues(auth.Cookies)
	if !c.IsLoggedIn() {
		return fmt.Errorf("restore: no session cookie: %w", core.ErrSessionExpired)
	}
	client := b.build(c, s.SeqID, s.SeqAt)
	var state json.RawMessage
	if len(auth.State) > 0 {
		if err := client.LoadState(auth.State); err != nil {
			// Usually over a day old; Snapshot reloads it.
			b.log.Info().Bool("too_old", errors.Is(err, instameow.ErrCachedStateTooOld)).Msg("saved client state not used")
		} else {
			state = auth.State
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return errClosed
	}
	b.client, b.state, b.exported = client, state, auth.Cookies
	return nil
}

// build returns a client that resumes events after seq ID seq.
func (b *Backend) build(c *cookies.Cookies, seq int64, at time.Time) upstream {
	return b.newClient(instameow.ClientParams{
		Cookies:      c,
		Log:          b.log,
		Settings:     exhttp.SensibleClientSettings,
		SeqID:        seq,
		SeqIDTS:      at,
		EventHandler: b.handle,
		// DisableTyping would also stop incoming typing notifications, so
		// the user's send_typing setting is applied in app instead.
	})
}

// Snapshot loads the inbox, resuming as the session allows (AGENTS.md
// §6.5). If Instagram rejects the saved state, it starts cold.
func (b *Backend) Snapshot(ctx context.Context) (core.User, []core.Thread, error) {
	me, threads, err := b.snapshot(ctx)
	if errors.Is(err, types.ErrPleaseReloadPage) {
		b.log.Info().Msg("saved state rejected; starting cold")
		if err = b.reset(); err == nil {
			me, threads, err = b.snapshot(ctx)
		}
	}
	if err != nil {
		return core.User{}, nil, fmt.Errorf("load inbox: %w", coreError(err))
	}
	return me, threads, nil
}

// snapshot loads the inbox: fast with the saved state, warm by reloading
// the state, or cold, which also resets the seq ID to the inbox's.
func (b *Backend) snapshot(ctx context.Context) (core.User, []core.Thread, error) {
	client, err := b.current()
	if err != nil {
		return core.User{}, nil, err
	}
	b.mu.Lock()
	hasState := b.state != nil
	b.mu.Unlock()

	var me core.User
	var mailbox *slidetypes.Mailbox
	if !client.HasSeqID() {
		b.log.Info().Msg("cold start")
		viewer, mb, err := client.LoadIndex(ctx)
		if err != nil {
			return core.User{}, nil, err
		}
		me.Username, me.Name, mailbox = viewer.GetUsername(), viewer.GetName(), mb
		// Live events continue from the inbox's seq ID; Connect sends this
		// once the snapshot is stored.
		b.mu.Lock()
		b.pending = append(b.pending, core.SeqAdvanced{SeqID: mb.UQSeqID, At: time.Now()})
		b.mu.Unlock()
	} else {
		if !hasState {
			b.log.Info().Msg("warm start")
			if _, err := client.ReloadIndex(ctx); err != nil {
				return core.User{}, nil, err
			}
		}
		resp, err := client.GetMailbox(ctx)
		if err != nil {
			return core.User{}, nil, err
		}
		if mailbox = resp.GetMailbox(); mailbox == nil {
			return core.User{}, nil, instameow.ErrMailboxMissing
		}
	}

	me.ID = core.UserID(client.GetOwnFBID())
	if me.ID == 0 {
		return core.User{}, nil, errors.New("no account ID from Instagram")
	}
	var threads []core.Thread
	for _, e := range mailbox.ThreadsByFolder.Edges {
		t := e.Node.AsIGDirectThread
		if t == nil {
			continue
		}
		b.learn(t)
		if me.Username == "" && t.Viewer != nil {
			me.Username, me.Name = t.Viewer.Username, t.Viewer.FullName
		}
		threads = append(threads, convertThread(t, me.ID, b.log))
	}
	// A warm or fast start with no threads has no username; the app keeps the
	// cached one.
	return me, append(threads, b.requests(ctx, client, me.ID)...), nil
}

// folderPending is the mailbox folder message requests wait in.
const folderPending = "PENDING"

// maxRequestPages caps the calls each snapshot spends on message requests. A
// page holds 5 threads.
const maxRequestPages = 4

// requests loads the newest message requests. The inbox matters more, so a
// failure only leaves them out: cached ones stay as they are.
func (b *Backend) requests(ctx context.Context, client upstream, me core.UserID) []core.Thread {
	var threads []core.Thread
	cursor := ""
	for range maxRequestPages {
		resp, err := client.PaginateMailbox(ctx, slidetypes.MakePaginateMailboxRequest(int64(me), cursor, folderPending, nil))
		if err != nil {
			b.log.Warn().Err(coreError(err)).Msg("message requests not loaded")
			break
		}
		if resp.Mailbox == nil {
			break
		}
		page := resp.Mailbox.ThreadsByFolder
		for _, e := range page.Edges {
			t := e.Node.AsIGDirectThread
			if t == nil {
				continue
			}
			b.learn(t)
			thread := convertThread(t, me, b.log)
			thread.Request = true // the folder asked for says so, whatever the thread does
			threads = append(threads, thread)
		}
		if cursor = page.PageInfo.EndCursor; !page.PageInfo.HasNextPage || cursor == "" {
			break
		}
	}
	return threads
}

// reset replaces the client with one without saved state or seq ID, so the
// next snapshot starts cold.
func (b *Backend) reset() error {
	b.mu.Lock()
	if err := b.readyLocked(); err != nil {
		b.mu.Unlock()
		return err
	}
	old := b.client
	b.client = b.build(old.GetCookies(), 0, time.Time{})
	b.state = nil
	b.mu.Unlock()
	old.Disconnect()
	return nil
}

// History returns up to n messages older than before, oldest first.
func (b *Backend) History(ctx context.Context, thread core.ThreadID, before core.MessageID, n int) ([]core.Message, bool, error) {
	client, err := b.current()
	if err != nil {
		return nil, false, err
	}
	ids, err := b.idsFor(ctx, client, thread)
	if errors.Is(err, errNoThreadYet) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	req := &slidetypes.PaginateMessagesRequest{ThreadID: ids.short, FirstN: n, InitialMessagePageCount: n}
	if before != "" {
		req.OlderThanMessageID = new(string(before))
	}
	for {
		resp, err := client.PaginateMessages(ctx, req)
		if err != nil {
			return nil, false, fmt.Errorf("load messages: %w", coreError(err))
		}
		t := resp.ThreadInfo.AsIGDirectThread
		if t == nil || t.Messages == nil {
			return nil, false, nil
		}
		msgs, info := convertMessages(t.Messages, thread, b.log), t.Messages.PageInfo
		if len(msgs) > 0 || !info.HasNextPage || info.EndCursor == "" {
			return msgs, info.HasNextPage, nil
		}
		// The page held only reaction log entries, and an empty page reads as
		// the end; page past it with the cursor, as upstream's backfill does.
		req.OlderThanMessageID, req.AfterCursor = nil, &info.EndCursor
	}
}

// NewOTID returns a fresh offline threading ID.
func (*Backend) NewOTID() string {
	return strconv.FormatInt(methods.GenerateEpochID(), 10)
}

// Send sends text to a thread, as a reply to replyTo unless it is "". Its
// echo arrives as a MessageAdded.
func (b *Backend) Send(ctx context.Context, thread core.ThreadID, text, otid string, replyTo core.MessageID) error {
	client, err := b.current()
	if err != nil {
		return err
	}
	req := &slidetypes.SendTextRequest{
		OfflineThreadingID: otid,
		Text:               slidetypes.SensitiveString{Value: text},
		SendAttribution:    new("igd_web_chat_tab:in_thread"),
	}
	switch ids, err := b.idsFor(ctx, client, thread); {
	case errors.Is(err, errNoThreadYet):
		// The first message creates the thread. RecipientIGIDs takes an
		// FBID despite its name, and a 1:1's key is the other user's FBID.
		// The echo's unknown short ID is looked up like any other.
		req.RecipientIGIDs = []string{strconv.FormatInt(int64(thread), 10)}
	case err != nil:
		return err
	default:
		req.IGThreadIGID = &ids.short
	}
	if replyTo != "" {
		// Upstream sets only this field for a reply.
		req.ReplyToMessageID = new(string(replyTo))
	}
	_, err = client.SendMessage(ctx, req)
	if err != nil {
		return fmt.Errorf("send: %w", coreError(err))
	}
	return nil
}

// MarkRead marks upTo's thread read up to upTo, in the two steps the web
// client uses.
func (b *Backend) MarkRead(ctx context.Context, upTo core.Message) error {
	client, err := b.current()
	if err != nil {
		return err
	}
	ids, err := b.idsFor(ctx, client, upTo.Thread)
	if err != nil {
		return err
	}
	meta := slidetypes.MarkReadMetadata{IGThreadIGID: ids.long}
	if _, err := client.MarkRead(ctx, &slidetypes.MarkReadRequest{
		Metadata: meta,
		Data:     slidetypes.MarkReadData{MessageID: string(upTo.ID), ItemID: new("")},
	}); err != nil {
		return fmt.Errorf("mark read: %w", coreError(err))
	}
	if _, err := client.MarkReadValidation(ctx, &slidetypes.MarkReadRequest{
		Metadata: meta,
		Data:     slidetypes.MarkReadData{MessageID: string(upTo.ID), MessageTimestampMS: jsontime.UnixMilliString{Time: upTo.At}},
	}); err != nil {
		return fmt.Errorf("mark read: %w", coreError(err))
	}
	return nil
}

// React sets or clears the user's reaction to msg. Instagram names the
// reaction being cleared, so a removal passes its emoji too. The result
// arrives as a ReactionAdded or ReactionRemoved delta.
func (b *Backend) React(ctx context.Context, thread core.ThreadID, msg core.MessageID, emoji string, remove bool) error {
	client, err := b.current()
	if err != nil {
		return err
	}
	ids, err := b.idsFor(ctx, client, thread)
	if err != nil {
		return err
	}
	status := slidetypes.ReactionStatusCreated
	if remove {
		status = slidetypes.ReactionStatusDeleted
	}
	if _, err := client.SendReaction(ctx, &slidetypes.CreateReactionRequest{Input: slidetypes.ReactionInput{
		Emoji:          variationselector.Remove(emoji), // as upstream sends it
		MessageID:      string(msg),
		ReactionStatus: status,
		ThreadID:       ids.short,
	}}); err != nil {
		return fmt.Errorf("react: %w", coreError(err))
	}
	return nil
}

// Edit replaces the text of one of the user's messages. The result arrives
// as an EditMessage delta.
func (b *Backend) Edit(ctx context.Context, thread core.ThreadID, msg core.MessageID, text string) error {
	client, err := b.current()
	if err != nil {
		return err
	}
	ids, err := b.idsFor(ctx, client, thread)
	if err != nil {
		return err
	}
	if _, err := client.EditMessage(ctx, &slidetypes.EditMessageRequest{
		ThreadID:           ids.short,
		Body:               slidetypes.SensitiveString{Value: text},
		OfflineThreadingID: b.NewOTID(),
		TargetMessageID:    string(msg),
	}); err != nil {
		return fmt.Errorf("edit: %w", coreError(err))
	}
	return nil
}

// Unsend takes back one of the user's messages. Unlike Edit, it takes the
// long thread ID, as upstream does. The result arrives as a DeleteMessage
// delta.
func (b *Backend) Unsend(ctx context.Context, thread core.ThreadID, msg core.MessageID) error {
	client, err := b.current()
	if err != nil {
		return err
	}
	ids, err := b.idsFor(ctx, client, thread)
	if err != nil {
		return err
	}
	if _, err := client.UnsendMessage(ctx, &slidetypes.UnsendMessageRequest{
		MessageID: string(msg),
		SendData:  slidetypes.SendData{ThreadID: ids.long},
	}); err != nil {
		return fmt.Errorf("unsend: %w", coreError(err))
	}
	return nil
}

// Mute mutes the thread until it's unmuted, or with muted false unmutes it.
// Other devices get a ChangeMuteSettings delta.
func (b *Backend) Mute(ctx context.Context, thread core.ThreadID, muted bool) error {
	client, err := b.current()
	if err != nil {
		return err
	}
	ids, err := b.idsFor(ctx, client, thread)
	if err != nil {
		return err
	}
	seconds := 0 // unmute
	if muted {
		seconds = -1 // forever
	}
	if _, err := client.MuteThread(ctx, &slidetypes.MuteThreadRequest{
		ThreadID:           ids.short,
		MuteSeconds:        seconds,
		OfflineThreadingID: b.NewOTID(),
	}); err != nil {
		return fmt.Errorf("mute: %w", coreError(err))
	}
	return nil
}

// AcceptRequest moves a message request to the inbox.
func (b *Backend) AcceptRequest(ctx context.Context, thread core.ThreadID) error {
	client, err := b.current()
	if err != nil {
		return err
	}
	ids, err := b.idsFor(ctx, client, thread)
	if err != nil {
		return err
	}
	if _, err := client.AcceptMessageRequest(ctx, &slidetypes.AcceptMessageRequestRequest{
		ThreadID:           ids.short,
		OfflineThreadingID: b.NewOTID(),
	}); err != nil {
		return fmt.Errorf("accept request: %w", coreError(err))
	}
	return nil
}

// Typing tells thread's members whether the user is typing. It needs the
// live connection.
func (b *Backend) Typing(ctx context.Context, thread core.ThreadID, active bool) error {
	client, err := b.current()
	if err != nil {
		return err
	}
	ids, err := b.idsFor(ctx, client, thread)
	if err != nil {
		return err
	}
	if err := client.SetTyping(ctx, ids.short, active); err != nil {
		return fmt.Errorf("typing: %w", coreError(err))
	}
	return nil
}

// idsFor returns a thread's IDs, looking them up for a thread not seen since
// the start (docs/ids.md): a 1:1's key is the other user's FBID, a group's
// is its short ID.
func (b *Backend) idsFor(ctx context.Context, client upstream, key core.ThreadID) (threadIDs, error) {
	if ids, ok := b.ids.get(key); ok {
		return ids, nil
	}
	if b.isNewDM(key) {
		return threadIDs{}, fmt.Errorf("look up thread %d: %w", key, errNoThreadYet)
	}
	got, err := client.FetchThreadID(ctx, int64(key))
	if err == nil {
		b.ids.add(key, threadIDs{short: got.ShortID, long: got.LongID})
	} else if ctx.Err() == nil {
		if t, gerr := b.fetchThread(ctx, client, strconv.FormatInt(int64(key), 10)); gerr != nil || t == nil {
			b.log.Debug().AnErr("group_lookup", gerr).Msg("no group with that key either")
		}
	}
	if ids, ok := b.ids.get(key); ok {
		return ids, nil
	}
	if errors.Is(err, instameow.ErrThreadNotFound) && ctx.Err() == nil {
		// No 1:1 thread with that key, and no group: a new DM that StartDM
		// found before a restart, whose first message never went. A group
		// whose GetThread failed is taken for one too, until a snapshot or a
		// delta brings its IDs.
		b.markNewDM(key)
		return threadIDs{}, fmt.Errorf("look up thread %d: %w", key, errNoThreadYet)
	}
	if err == nil {
		err = errors.New("no thread IDs from Instagram")
	}
	return threadIDs{}, fmt.Errorf("look up thread %d: %w", key, coreError(err))
}

// fetchThread fetches a thread by short ID and records its IDs. It returns
// nil if the result isn't a thread termeownal can show.
func (b *Backend) fetchThread(ctx context.Context, client upstream, short string) (*slidetypes.ThreadInfo, error) {
	resp, err := client.GetThread(ctx, slidetypes.MakeGetThreadInfoRequest(short))
	if err != nil {
		return nil, fmt.Errorf("get thread: %w", coreError(err))
	}
	t := resp.ThreadInfo.AsIGDirectThread
	if t != nil {
		b.learn(t)
	}
	return t, nil
}

// learn records a thread's IDs and its members' FBIDs by IGID, which
// typing notifications need.
func (b *Backend) learn(t *slidetypes.ThreadInfo) {
	b.ids.add(core.ThreadID(t.ThreadKey), idsOf(t))
	for _, u := range t.Users {
		if u != nil {
			b.ids.addUser(u.ID, core.UserID(u.InteropMessagingUserFBID))
		}
	}
}

// Connect runs the live connection; upstream reconnects on its own. It
// returns when ctx is done, Close is called, or the login stops working. It
// also returns after sending ResyncNeeded when Instagram asks for a new
// snapshot, or when the connection is due a refresh (AGENTS.md §6.5).
func (b *Backend) Connect(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	b.mu.Lock()
	err := b.readyLocked()
	if err == nil {
		err = b.authErr
	}
	client, pending := b.client, b.pending
	if err == nil {
		b.wg.Add(1)
		b.pending, b.resync, b.stopConnect = nil, false, cancel
	}
	b.mu.Unlock()
	if err != nil {
		return err
	}
	defer b.wg.Done()
	defer context.AfterFunc(b.ctx, cancel)()

	if b.send(ctx, pending...) == nil && b.checkSession(ctx) == nil {
		run, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			b.watch(run, stop, client)
		}()
		client.Connect(run)
		stop()
		<-done
	}
	return b.stopped(ctx)
}

// sleepJump is how far the wall clock must jump past a tick to count as a
// wake from sleep.
const sleepJump = 2 * time.Minute

// watch runs beside client.Connect(run). After a wake from sleep it
// reconnects at once, since the old socket is likely dead. Once the
// connection is refreshEvery old it drops the saved state and calls stop,
// so Connect asks for a resync: the next Snapshot reloads the state, as a
// warm start does, and the connection resumes from the same seq ID.
func (b *Backend) watch(run context.Context, stop context.CancelFunc, client upstream) {
	t := time.NewTicker(b.tick)
	defer t.Stop()
	start := b.now()
	last := start
	for {
		select {
		case <-run.Done():
			return
		case <-t.C:
		}
		now := b.now()
		switch {
		case b.refreshEvery > 0 && now.Sub(start) >= b.refreshEvery:
			b.log.Info().Msg("refreshing the connection")
			b.mu.Lock()
			b.state, b.resync = nil, true
			b.mu.Unlock()
			stop()
			return
		case now.Sub(last) > b.tick+sleepJump:
			b.log.Info().Msg("woke from sleep; reconnecting")
			client.ForceReconnect()
		}
		last = now
	}
}

// stopped says why Connect stopped, sending ResyncNeeded if that's why.
func (b *Backend) stopped(ctx context.Context) error {
	b.mu.Lock()
	closed, authErr, resync := b.closed, b.authErr, b.resync
	b.stopConnect, b.resync = nil, false
	b.mu.Unlock()
	switch {
	case closed:
		return nil
	case authErr != nil:
		return authErr
	case ctx.Err() != nil:
		return ctx.Err()
	case resync:
		return b.send(ctx, core.ResyncNeeded{})
	}
	return errors.New("connection closed")
}

// Events returns the event channel. Close closes it.
func (b *Backend) Events() <-chan core.Event { return b.events }

// ExportAuth returns the cookies and client state to save, even after Close.
func (b *Backend) ExportAuth() (core.AuthData, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.client == nil {
		return nil, fmt.Errorf("instagram: not restored: %w", core.ErrSessionExpired)
	}
	values := b.client.GetCookies().GetAll()
	auth, err := json.Marshal(authData{Cookies: values, State: b.state})
	if err != nil {
		return nil, fmt.Errorf("encode login: %w", err)
	}
	b.exported, b.stateDirty = values, false
	return auth, nil
}

// Close disconnects, waits for the event handler, and closes Events.
func (b *Backend) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	client := b.client
	b.mu.Unlock()

	b.cancel()
	if client != nil {
		client.Disconnect()
	}
	b.wg.Wait()
	close(b.events)
}

// current returns the client, or why it can't be used.
func (b *Backend) current() (upstream, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.readyLocked(); err != nil {
		return nil, err
	}
	return b.client, nil
}

// readyLocked reports why the backend can't be used, if it can't.
func (b *Backend) readyLocked() error {
	switch {
	case b.closed:
		return errClosed
	case b.client == nil:
		return fmt.Errorf("instagram: not restored: %w", core.ErrSessionExpired)
	}
	return nil
}
