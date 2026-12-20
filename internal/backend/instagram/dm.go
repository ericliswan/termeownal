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
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"go.mau.fi/mautrix-meta/pkg/instameow"

	"termeownal/internal/core"
)

// errNoThreadYet is returned for a new DM that has no thread on Instagram
// until its first message.
var errNoThreadYet = errors.New("no Instagram thread until the first message")

// SearchUsers finds people to message, as Instagram's new message picker
// does.
func (b *Backend) SearchUsers(ctx context.Context, query string) ([]core.User, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	client, err := b.current()
	if err != nil {
		return nil, err
	}
	resp, err := client.SearchUsers(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("search users: %w", coreError(err))
	}
	me := client.GetOwnFBID()
	var users []core.User
	for _, r := range resp.Data.Results {
		// Results without an FBID can't be messaged through this API.
		if r == nil || r.InteropMessagingUserFBID == 0 || r.InteropMessagingUserFBID == me {
			continue
		}
		users = append(users, core.User{ID: core.UserID(r.InteropMessagingUserFBID), Username: r.Username, Name: r.FullName})
	}
	return users, nil
}

// StartDM returns the 1:1 thread with someone. A 1:1 thread's key is the
// other user's FBID; if Instagram has no such thread, the thread is empty
// and the first Send creates it (docs/ids.md §6).
func (b *Backend) StartDM(ctx context.Context, with core.User) (core.Thread, error) {
	client, err := b.current()
	if err != nil {
		return core.Thread{}, err
	}
	key := core.ThreadID(with.ID)
	got, err := client.FetchThreadID(ctx, int64(with.ID))
	if errors.Is(err, instameow.ErrThreadNotFound) {
		b.markNewDM(key)
		return core.Thread{ID: key, Title: cmp.Or(with.Name, with.Username), Members: []core.User{with}}, nil
	}
	if err != nil {
		return core.Thread{}, fmt.Errorf("start DM: %w", coreError(err))
	}
	b.ids.add(key, threadIDs{short: got.ShortID, long: got.LongID})
	t, err := b.fetchThread(ctx, client, got.ShortID)
	if err != nil {
		return core.Thread{}, fmt.Errorf("start DM: %w", err)
	}
	if t == nil {
		return core.Thread{}, errors.New("start DM: not a thread termeownal can show")
	}
	return convertThread(t, core.UserID(client.GetOwnFBID()), b.log), nil
}

// markNewDM records that Instagram has no thread with key, a 1:1's key,
// until its first message.
func (b *Backend) markNewDM(key core.ThreadID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.newDMs[key] = true
}

// isNewDM reports whether key is a new DM that Instagram has no thread for
// yet: a lookup said so and no thread with that key has been seen since.
func (b *Backend) isNewDM(key core.ThreadID) bool {
	if _, ok := b.ids.get(key); ok {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.newDMs[key]
}
