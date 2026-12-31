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

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"termeownal/internal/core"
)

// Every write below can be repeated without changing the result: live
// events are delivered at least once (AGENTS.md §6.4).

// notMe matches messages someone else sent. With no account cached it
// matches all of them.
const notMe = "sender_fbid IS NOT (SELECT fbid FROM account)"

const messageCols = "id, thread_key, sender_fbid, ts_ms, content_type, text, otid, send_state, " +
	"reply_to_id, reply_sender_fbid, reply_text, reply_content_type, edited_at_ms, unsent, " +
	"label, reply_label, forwarded"

// Snapshot returns the cached account (the zero User if none) and every
// cached thread, most recently active first, each with its newest n messages,
// oldest first.
func (s *Store) Snapshot(ctx context.Context, n int) (core.User, []core.Thread, error) {
	var me core.User
	var threads []core.Thread
	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, "SELECT fbid, username, display_name FROM account").
			Scan(&me.ID, &me.Username, &me.Name)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if threads, err = readThreads(ctx, tx); err != nil {
			return err
		}
		for i := range threads {
			if threads[i].Messages, err = messagesBefore(ctx, tx, threads[i].ID, "", n); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return core.User{}, nil, fmt.Errorf("read cache: %w", err)
	}
	return me, threads, nil
}

// readThreads returns every thread with its members, without messages.
func readThreads(ctx context.Context, tx *sql.Tx) ([]core.Thread, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT thread_key, title, is_group, last_activity_ms, unread, muted, request FROM threads
		ORDER BY last_activity_ms DESC, thread_key`)
	if err != nil {
		return nil, err
	}
	var threads []core.Thread
	index := map[core.ThreadID]int{}
	for rows.Next() {
		var t core.Thread
		var ms int64
		if err := rows.Scan(&t.ID, &t.Title, &t.IsGroup, &ms, &t.Unread, &t.Muted, &t.Request); err != nil {
			_ = rows.Close()
			return nil, err
		}
		t.LastActivity = time.UnixMilli(ms)
		index[t.ID] = len(threads)
		threads = append(threads, t)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}

	// rowid order is the order PutThreads inserted the members in.
	rows, err = tx.QueryContext(ctx, `
		SELECT m.thread_key, u.fbid, u.username, u.full_name, m.read_up_to_ms
		FROM thread_members m JOIN users u ON u.fbid = m.user_fbid
		ORDER BY m.thread_key, m.rowid`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var key core.ThreadID
		var u core.User
		var readMS int64
		if err := rows.Scan(&key, &u.ID, &u.Username, &u.Name, &readMS); err != nil {
			return nil, err
		}
		i, ok := index[key]
		if !ok {
			continue
		}
		t := &threads[i]
		t.Members = append(t.Members, u)
		if readMS > 0 {
			if t.ReadUpTo == nil {
				t.ReadUpTo = map[core.UserID]time.Time{}
			}
			t.ReadUpTo[u.ID] = time.UnixMilli(readMS)
		}
	}
	return threads, rows.Err()
}

// PutThreads stores threads from a snapshot: their details, members, unread,
// muted and request state, and the messages that come with them. Cached
// threads missing from the list are kept.
func (s *Store) PutThreads(ctx context.Context, threads []core.Thread) error {
	return s.putThreads(ctx, threads, false)
}

// UpdateThread stores a thread like PutThreads, but one already cached keeps
// its muted and request state (core.Thread.Muted, core.Thread.Request).
func (s *Store) UpdateThread(ctx context.Context, t core.Thread) error {
	return s.putThreads(ctx, []core.Thread{t}, true)
}

func (s *Store) putThreads(ctx context.Context, threads []core.Thread, keepState bool) error {
	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		for _, t := range threads {
			if err := putThread(ctx, tx, t, keepState); err != nil {
				return fmt.Errorf("thread %d: %w", t.ID, err)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("cache threads: %w", err)
	}
	return nil
}

func putThread(ctx context.Context, tx *sql.Tx, t core.Thread, keepState bool) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO threads (thread_key, title, is_group, last_activity_ms, unread, muted, request) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7)
		ON CONFLICT (thread_key) DO UPDATE SET
			title = excluded.title,
			is_group = excluded.is_group,
			last_activity_ms = max(last_activity_ms, excluded.last_activity_ms),
			unread = excluded.unread,
			muted = iif(?8, muted, excluded.muted),
			request = iif(?8, request, excluded.request)`,
		t.ID, t.Title, t.IsGroup, t.LastActivity.UnixMilli(), t.Unread, t.Muted, t.Request, keepState)
	if err != nil {
		return err
	}
	// Members are written again in t's order, keeping the latest read
	// watermark of each.
	read, err := readUpTo(ctx, tx, t.ID)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM thread_members WHERE thread_key = ?", t.ID); err != nil {
		return err
	}
	for _, u := range t.Members {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO users (fbid, username, full_name) VALUES (?, ?, ?)
			ON CONFLICT (fbid) DO UPDATE SET username = excluded.username, full_name = excluded.full_name`,
			u.ID, u.Username, u.Name)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO thread_members (thread_key, user_fbid, read_up_to_ms) VALUES (?, ?, ?)
			ON CONFLICT DO NOTHING`, t.ID, u.ID, max(read[u.ID], t.ReadUpTo[u.ID].UnixMilli()))
		if err != nil {
			return err
		}
	}
	if err := trimGap(ctx, tx, t.ID, t.Messages); err != nil {
		return err
	}
	for _, m := range t.Messages {
		if err := putServerMessage(ctx, tx, m); err != nil {
			return err
		}
	}
	return nil
}

// readUpTo returns each cached member's read watermark in a thread, in
// milliseconds.
func readUpTo(ctx context.Context, tx *sql.Tx, thread core.ThreadID) (map[core.UserID]int64, error) {
	rows, err := tx.QueryContext(ctx, "SELECT user_fbid, read_up_to_ms FROM thread_members WHERE thread_key = ?", thread)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	read := map[core.UserID]int64{}
	for rows.Next() {
		var u core.UserID
		var ms int64
		if err := rows.Scan(&u, &ms); err != nil {
			return nil, err
		}
		read[u] = ms
	}
	return read, rows.Err()
}

// AddMessage stores a live message, or a local one being sent (State is not
// Sent, and ID is chosen by the caller). A new message from someone else
// marks its thread unread. The echo of a message sent from here (same OTID)
// replaces the local copy.
func (s *Store) AddMessage(ctx context.Context, m core.Message) error {
	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		added, err := putMessage(ctx, tx, m)
		if err != nil || !added {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE threads SET unread = 1 WHERE thread_key = ? AND ? IS NOT (SELECT fbid FROM account)",
			m.Thread, m.Sender)
		return err
	})
	if err != nil {
		return fmt.Errorf("cache message: %w", err)
	}
	return nil
}

// AddFirstMessage stores m, a local message being sent, with t, the empty
// thread of a new DM, which exists only on this side until m's echo. A
// cached thread with t's ID is left as it is.
func (s *Store) AddFirstMessage(ctx context.Context, t core.Thread, m core.Message) error {
	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		var cached bool
		err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM threads WHERE thread_key = ?)", t.ID).Scan(&cached)
		if err != nil {
			return err
		}
		if !cached {
			t.Messages = nil
			if err := putThread(ctx, tx, t, false); err != nil {
				return err
			}
		}
		_, err = putMessage(ctx, tx, m)
		return err
	})
	if err != nil {
		return fmt.Errorf("cache first message: %w", err)
	}
	return nil
}

// putMessage stores m unless it is cached already, and reports whether it
// was added.
func putMessage(ctx context.Context, tx *sql.Tx, m core.Message) (bool, error) {
	if m.OTID != "" {
		if m.State == core.Sent {
			// An echo: drop the local copy, whether pending or failed.
			_, err := tx.ExecContext(ctx, "DELETE FROM messages WHERE otid = ? AND send_state <> 0 AND id <> ?", m.OTID, m.ID)
			if err != nil {
				return false, err
			}
		} else {
			// The echo can win the race against storing the local copy.
			var echoed bool
			err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM messages WHERE otid = ? AND send_state = 0)", m.OTID).
				Scan(&echoed)
			if err != nil || echoed {
				return false, err
			}
		}
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO messages (`+messageCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO NOTHING`,
		m.ID, m.Thread, m.Sender, m.At.UnixMilli(), m.ContentType, m.Text, m.OTID, m.State,
		m.ReplyTo.ID, m.ReplyTo.Sender, m.ReplyTo.Text, m.ReplyTo.ContentType, editedMS(m.EditedAt), m.Unsent,
		m.Label, m.ReplyTo.Label, m.Forwarded)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	_, err = tx.ExecContext(ctx, "UPDATE threads SET last_activity_ms = max(last_activity_ms, ?) WHERE thread_key = ?",
		m.At.UnixMilli(), m.Thread)
	return err == nil, err
}

// putServerMessage stores m, fetched from the server with its current
// reactions, which replace the cached ones.
// shortcut: a page fetched before a live reaction and stored after it undoes
// the reaction until the thread is opened again; compare reaction times if
// that's noticed.
func putServerMessage(ctx context.Context, tx *sql.Tx, m core.Message) error {
	if _, err := putMessage(ctx, tx, m); err != nil {
		return err
	}
	if !m.EditedAt.IsZero() {
		if err := editMessage(ctx, tx, m.ID, m.Text, m.EditedAt); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM reactions WHERE message_id = ?", m.ID); err != nil {
		return err
	}
	for _, r := range m.Reactions {
		if err := putReaction(ctx, tx, m.ID, r); err != nil {
			return err
		}
	}
	return nil
}

func putReaction(ctx context.Context, tx execer, msg core.MessageID, r core.Reaction) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO reactions (message_id, user_fbid, emoji, log_message_id) VALUES (?, ?, ?, ?)
		ON CONFLICT (message_id, user_fbid) DO UPDATE SET emoji = excluded.emoji, log_message_id = excluded.log_message_id`,
		msg, r.User, r.Emoji, r.ID)
	return err
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// editedMS is t in Unix milliseconds, or 0 for the zero time (not edited).
func editedMS(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func editMessage(ctx context.Context, tx execer, msg core.MessageID, text string, at time.Time) error {
	// <= rather than <, so an edit replayed with the same time is harmless,
	// while an older one never undoes a newer one.
	_, err := tx.ExecContext(ctx, "UPDATE messages SET text = ?1, edited_at_ms = ?2 WHERE id = ?3 AND edited_at_ms <= ?2 AND NOT unsent",
		text, editedMS(at), msg)
	return err
}

// EditMessage changes a cached message's text, unless it was unsent or a
// newer edit is cached.
func (s *Store) EditMessage(ctx context.Context, msg core.MessageID, text string, at time.Time) error {
	if err := editMessage(ctx, s.db, msg, text, at); err != nil {
		return fmt.Errorf("cache edit: %w", err)
	}
	return nil
}

// UnsendMessage marks a cached message unsent and forgets its content and
// reactions.
func (s *Store) UnsendMessage(ctx context.Context, msg core.MessageID) error {
	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE messages SET text = '', label = '', content_type = '', forwarded = 0, unsent = 1 WHERE id = ?", msg)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM reactions WHERE message_id = ?", msg)
		return err
	})
	if err != nil {
		return fmt.Errorf("cache unsend: %w", err)
	}
	return nil
}

// PutReaction stores member r.User's reaction to message msg, replacing
// their earlier one.
func (s *Store) PutReaction(ctx context.Context, msg core.MessageID, r core.Reaction) error {
	if err := putReaction(ctx, s.db, msg, r); err != nil {
		return fmt.Errorf("cache reaction: %w", err)
	}
	return nil
}

// RemoveReaction deletes member user's reaction to message msg. If user is
// 0, it deletes the reaction whose ID is id instead. It returns the message
// and member the removed reaction belonged to; user stays 0 if it was
// unknown and no reaction with that ID is cached.
func (s *Store) RemoveReaction(ctx context.Context, msg core.MessageID, user core.UserID, id string) (core.MessageID, core.UserID, error) {
	var err error
	switch {
	case user != 0:
		_, err = s.db.ExecContext(ctx, "DELETE FROM reactions WHERE message_id = ? AND user_fbid = ?", msg, user)
	case id != "":
		err = s.db.QueryRowContext(ctx, "DELETE FROM reactions WHERE log_message_id = ? RETURNING message_id, user_fbid", id).
			Scan(&msg, &user)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
	}
	if err != nil {
		return msg, user, fmt.Errorf("cache reaction removal: %w", err)
	}
	return msg, user, nil
}

// trimGap keeps a thread's cached messages contiguous when page, its newest
// messages from the server, is stored. If page doesn't reach back to a
// cached message, messages between them may be missing, so the sent ones
// older than page are dropped; paging back fetches them again. Local
// messages not yet sent are kept.
func trimGap(ctx context.Context, tx *sql.Tx, thread core.ThreadID, page []core.Message) error {
	// shortcut: a thread snapshot without messages leaves cached messages alone, so a gap can hide messages; trim by LastActivity if a backend ever returns threads without messages.
	if len(page) == 0 {
		return nil
	}
	oldest := slices.MinFunc(page, func(a, b core.Message) int { return a.At.Compare(b.At) })
	var overlaps bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM messages WHERE id = ?)", oldest.ID).Scan(&overlaps)
	if err != nil || overlaps {
		return err
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM messages WHERE thread_key = ? AND send_state = 0 AND (ts_ms, id) < (?, ?)",
		thread, oldest.At.UnixMilli(), oldest.ID)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE threads SET history_complete = 0 WHERE thread_key = ?", thread)
	return err
}

// MarkRead records that a thread was read up to until. The thread stays
// unread if someone else wrote after until, so an old read arriving late
// changes nothing.
func (s *Store) MarkRead(ctx context.Context, thread core.ThreadID, until time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE threads SET unread = 0
		WHERE thread_key = ?1 AND NOT EXISTS (
			SELECT 1 FROM messages WHERE thread_key = ?1 AND ts_ms > ?2 AND `+notMe+`)`,
		thread, until.UnixMilli())
	if err != nil {
		return fmt.Errorf("cache read state: %w", err)
	}
	return nil
}

// SetMuted records that the user muted or unmuted a thread. An unknown
// thread is ignored; the next snapshot carries it.
func (s *Store) SetMuted(ctx context.Context, thread core.ThreadID, muted bool) error {
	if _, err := s.db.ExecContext(ctx, "UPDATE threads SET muted = ? WHERE thread_key = ?", muted, thread); err != nil {
		return fmt.Errorf("cache muted: %w", err)
	}
	return nil
}

// SetRequest records that a thread became a message request or stopped being
// one. An unknown thread is ignored; the next snapshot carries it.
func (s *Store) SetRequest(ctx context.Context, thread core.ThreadID, request bool) error {
	if _, err := s.db.ExecContext(ctx, "UPDATE threads SET request = ? WHERE thread_key = ?", request, thread); err != nil {
		return fmt.Errorf("cache request: %w", err)
	}
	return nil
}

// PutReadReceipt records that member user has read a thread up to upTo. An
// older receipt arriving late changes nothing. A receipt for someone not
// cached as a member is dropped; the next snapshot of the thread carries it.
func (s *Store) PutReadReceipt(ctx context.Context, thread core.ThreadID, user core.UserID, upTo time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE thread_members SET read_up_to_ms = max(read_up_to_ms, ?)
		WHERE thread_key = ? AND user_fbid = ?`,
		upTo.UnixMilli(), thread, user)
	if err != nil {
		return fmt.Errorf("cache read receipt: %w", err)
	}
	return nil
}

// FailUnsent marks every local message still Sending as SendFailed. Call it
// at start, before anything is sent: a message left Sending was cut off by
// the last exit. While running, the UI tracks send states; only the echo
// marks a message Sent.
func (s *Store) FailUnsent(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "UPDATE messages SET send_state = ? WHERE send_state = ?", core.SendFailed, core.Sending)
	if err != nil {
		return fmt.Errorf("cache send state: %w", err)
	}
	return nil
}

// PutHistory stores a page of a thread's history fetched from the server:
// msgs, oldest first, are the messages before message before (the newest
// ones if before is ""), and more says whether older ones exist. A page
// whose before is no longer cached is ignored.
func (s *Store) PutHistory(ctx context.Context, thread core.ThreadID, before core.MessageID, msgs []core.Message, more bool) error {
	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		if before == "" {
			if err := trimGap(ctx, tx, thread, msgs); err != nil {
				return err
			}
		} else {
			var cached bool
			err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM messages WHERE id = ? AND thread_key = ?)", before, thread).
				Scan(&cached)
			if err != nil || !cached {
				return err
			}
		}
		for _, m := range msgs {
			if err := putServerMessage(ctx, tx, m); err != nil {
				return err
			}
		}
		if more {
			return nil
		}
		_, err := tx.ExecContext(ctx, "UPDATE threads SET history_complete = 1 WHERE thread_key = ?", thread)
		return err
	})
	if err != nil {
		return fmt.Errorf("cache history: %w", err)
	}
	return nil
}

// History returns up to n cached messages of a thread older than message
// before (the newest if before is ""), oldest first. more reports whether
// older messages exist, cached or on the server.
func (s *Store) History(ctx context.Context, thread core.ThreadID, before core.MessageID, n int) ([]core.Message, bool, error) {
	var msgs []core.Message
	var more bool
	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		var err error
		if msgs, err = messagesBefore(ctx, tx, thread, before, n+1); err != nil {
			return err
		}
		if len(msgs) > n {
			msgs, more = msgs[1:], true
			return nil
		}
		var complete bool
		err = tx.QueryRowContext(ctx, "SELECT history_complete FROM threads WHERE thread_key = ?", thread).Scan(&complete)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		more = !complete
		return nil
	})
	if err != nil {
		return nil, false, fmt.Errorf("read cached history: %w", err)
	}
	return msgs, more, nil
}

// messagesBefore returns up to n of a thread's messages older than message
// before (the newest if before is ""), oldest first.
func messagesBefore(ctx context.Context, tx *sql.Tx, thread core.ThreadID, before core.MessageID, n int) ([]core.Message, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT `+messageCols+` FROM messages
		WHERE thread_key = ?1 AND (?2 = '' OR (ts_ms, id) < (SELECT ts_ms, id FROM messages WHERE id = ?2))
		ORDER BY ts_ms DESC, id DESC LIMIT ?3`,
		thread, before, n)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var msgs []core.Message
	for rows.Next() {
		var m core.Message
		var ms, editMS int64
		q := &m.ReplyTo
		if err := rows.Scan(&m.ID, &m.Thread, &m.Sender, &ms, &m.ContentType, &m.Text, &m.OTID, &m.State,
			&q.ID, &q.Sender, &q.Text, &q.ContentType, &editMS, &m.Unsent,
			&m.Label, &q.Label, &m.Forwarded); err != nil {
			return nil, err
		}
		m.At = time.UnixMilli(ms)
		if editMS != 0 {
			m.EditedAt = time.UnixMilli(editMS)
		}
		msgs = append(msgs, m)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	slices.Reverse(msgs)
	for i := range msgs {
		if msgs[i].Reactions, err = reactions(ctx, tx, msgs[i].ID); err != nil {
			return nil, err
		}
	}
	return msgs, nil
}

// reactions returns a message's cached reactions in the order they were
// first stored.
func reactions(ctx context.Context, tx *sql.Tx, msg core.MessageID) ([]core.Reaction, error) {
	rows, err := tx.QueryContext(ctx, "SELECT user_fbid, emoji, log_message_id FROM reactions WHERE message_id = ? ORDER BY rowid", msg)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []core.Reaction
	for rows.Next() {
		var r core.Reaction
		if err := rows.Scan(&r.User, &r.Emoji, &r.ID); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
