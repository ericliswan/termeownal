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

package core

import "context"

// Backend is a logged-in chat service. Call Restore first; after that the
// methods are safe for concurrent use.
type Backend interface {
	// Restore builds the client from a saved session.
	Restore(ctx context.Context, s Session) error

	// Snapshot fetches the logged-in user and the most recent threads. The
	// user's Username and Name are empty if the backend can't tell them. The
	// app calls it from the goroutine that reads Events, so it must not wait
	// for Events to be read.
	Snapshot(ctx context.Context) (me User, threads []Thread, err error)

	// History returns up to n messages older than before, oldest first, and
	// whether older ones remain. An empty before means the newest messages.
	History(ctx context.Context, thread ThreadID, before MessageID, n int) (msgs []Message, more bool, err error)

	// NewOTID returns a fresh offline threading ID for Send.
	NewOTID() string

	// Send sends text, as a reply to message replyTo unless it is "".
	// Success means the service accepted it; the message counts as sent when
	// its echo arrives as a MessageAdded with the same OTID. Retrying with the
	// same OTID can't create a duplicate.
	Send(ctx context.Context, thread ThreadID, text, otid string, replyTo MessageID) error

	// MarkRead marks upTo's thread read up to and including upTo.
	MarkRead(ctx context.Context, upTo Message) error

	// React sets the user's reaction to msg, replacing any other, or with
	// remove clears it; emoji is then the reaction being cleared. It arrives
	// back as a ReactionAdded or ReactionRemoved.
	React(ctx context.Context, thread ThreadID, msg MessageID, emoji string, remove bool) error

	// Edit replaces the text of msg, one of the user's own messages. It
	// arrives back as a MessageEdited.
	Edit(ctx context.Context, thread ThreadID, msg MessageID, text string) error

	// Unsend takes back msg, one of the user's own messages, for everyone. It
	// arrives back as a MessageUnsent.
	Unsend(ctx context.Context, thread ThreadID, msg MessageID) error

	// Mute turns the thread's notifications off until turned on again, or
	// with muted false turns them on. It may arrive back as a ThreadMuted.
	Mute(ctx context.Context, thread ThreadID, muted bool) error

	// AcceptRequest moves a message request to the inbox, which tells the
	// sender it was accepted. It may arrive back as a ThreadRequest.
	AcceptRequest(ctx context.Context, thread ThreadID) error

	// SearchUsers finds people the user can message, best matches first.
	SearchUsers(ctx context.Context, query string) ([]User, error)

	// StartDM returns the 1:1 thread with someone SearchUsers found, with
	// its newest messages if the backend returns them. If they have never
	// talked, it returns an empty thread that exists only on this side:
	// History finds no messages in it, and the service creates it on the
	// first Send, whose echo arrives after a ThreadUpdated for it. History
	// and Send work the same way after a restart, without StartDM, for such
	// a thread cached with a first message that failed.
	StartDM(ctx context.Context, with User) (Thread, error)

	// Typing tells thread's members whether the user is typing. Without a
	// stop, they stop seeing it a few seconds after the last start.
	Typing(ctx context.Context, thread ThreadID, active bool) error

	// Connect runs the live connection, reconnecting on its own, and blocks
	// until ctx is cancelled, Close is called, or the backend sends
	// ResyncNeeded.
	Connect(ctx context.Context) error

	// Events delivers live events in order. It is closed by Close.
	Events() <-chan Event

	// ExportAuth returns the current login data to save. It changes while
	// the backend runs; SessionChanged says when to export again. It works
	// after Close, for a final save.
	ExportAuth() (AuthData, error)

	// Close disconnects and closes the Events channel.
	Close()
}
