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
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"termeownal/internal/core"
)

// Content types as Instagram reports them (docs/ids.md §6).
const (
	contentText        = "TEXT"
	contentReactionLog = "REACTION_LOG_XMAT"
	contentSticker     = "CUTOUT_STICKER_XMA"
)

// samples are messages that aren't plain text, one of each kind the user is
// likely to get. The type names are made up; only the labels are shown.
var samples = []core.Message{
	{ContentType: "FAKE_IMAGE", Label: "photo"},
	{ContentType: "FAKE_AUDIO", Label: "voice 0:08"},
	{ContentType: "FAKE_REEL", Label: "reel by @cat.videos", Text: "this is so you"},
	{ContentType: "FAKE_VIDEO", Label: "video 0:12"},
	{ContentType: "FAKE_RAVEN", Label: "view-once photo"},
	{ContentType: "FAKE_IMAGE", Label: "3 photos", Forwarded: true},
}

var me = core.User{ID: 100, Username: "meow.tester", Name: "Meow Tester"}

var people = []core.User{
	{ID: 101, Username: "priya.sharma", Name: "Priya Sharma"},
	{ID: 102, Username: "james.oc", Name: "James O'Connor"},
	{ID: 103, Username: "sofia.rossi", Name: "Sofia Rossi"},
	{ID: 104, Username: "tom_hughes", Name: "Tom Hughes"},
	{ID: 105, Username: "aisha.b", Name: "Aisha Bello"},
	{ID: 106, Username: "ben.carter", Name: "Ben Carter"},
	{ID: 107, Username: "chloe.w", Name: "Chloe Wong"},
	{ID: 108, Username: "dan.plays", Name: "Dan 🎸"},
	{ID: 109, Username: "katya.v", Name: "Катя"},
	{ID: 110, Username: "yuki.t", Name: "ゆき"},
	{ID: 111, Username: "lucas.m", Name: "Lucas Martin"},
	{ID: 112, Username: "hannah.k", Name: "Hannah Kim"},
}

// strangers are people the user has never messaged: SearchUsers finds them,
// and StartDM gives an empty thread with them until the first message.
var strangers = []core.User{
	{ID: 201, Username: "olivia.green", Name: "Olivia Green"},
	{ID: 202, Username: "sam.patel", Name: "Sam Patel"},
	{ID: 203, Username: "priya.s.art", Name: "Priya S."},
}

// requesters have each sent the user a message request.
var requesters = []core.User{
	{ID: 301, Username: "bento.club", Name: "Bento Club"},
	{ID: 302, Username: "theo.marsh", Name: "Theo Marsh"},
}

// threadSpecs lists the canned threads, most recent first. A 1:1 thread's ID
// is the other person's user ID, as on Instagram; a group gets its own.
var threadSpecs = []struct {
	id       core.ThreadID // 0 for a 1:1
	title    string        // empty: the backend fills it in
	members  []int         // indexes into people
	messages int
	unread   bool
	muted    bool
}{
	{members: []int{0}, messages: 180, unread: true},
	{id: 9001, title: "COMP2003 project", members: []int{1, 2, 5, 6}, messages: 1500, unread: true},
	{members: []int{3}, messages: 64},
	{id: 9002, members: []int{1, 5, 6}, messages: 25},
	{members: []int{4}, messages: 400, unread: true},
	{members: []int{7}, messages: 9},
	{id: 9003, title: "Film Society 🎬", members: []int{8, 9, 10, 11, 0}, messages: 120, muted: true},
	{members: []int{9}, messages: 1},
	{members: []int{10}, messages: 75},
	{members: []int{11}, messages: 260},
}

var lines = []string{
	"hey!",
	"has anyone started the report yet",
	"I can do the intro and the lit review",
	"lol",
	"omw",
	"in the library, 3rd floor, come find me",
	"ok",
	"😭😭😭",
	"what time tomorrow?",
	"around 7 works for me",
	"slides are here https://example.com/slides/week-9",
	"no way",
	"the deadline got moved to Friday, which is great, except now it clashes with the stats exam, so not that great",
	"明日の試験がんばってね",
	"Встретимся в библиотеке?",
	"thank you!!",
	"👀",
	"brb",
	"Okay so long story: I went to the lecture, it was cancelled and nobody told us, so I went to the café, ran into half the society, and somehow I'm now running the bake sale. I don't even bake.",
	"sounds good",
	"haha yes",
	"wait what",
	"good luck tomorrow 🍀",
	"coffee before the lecture? ☕",
	"are you coming to the social on Thursday",
	"just submitted it 🎉",
}

// seedThread is a thread with its full history, oldest first.
type seedThread struct {
	core.Thread
	history []core.Message
}

// view returns a copy of the thread as Snapshot shows it, with its newest
// messages.
func (t *seedThread) view() core.Thread {
	v := t.Thread
	v.Members = slices.Clone(t.Members)
	v.ReadUpTo = maps.Clone(t.ReadUpTo)
	v.Messages = slices.Clone(t.history[max(0, len(t.history)-snapshotMessages):])
	return v
}

var reactions = []string{"❤️", "😂", "👍", "😮"}

// seedData builds the canned threads. The same now gives the same data.
func seedData(now time.Time) []*seedThread {
	rng := rand.New(rand.NewPCG(1, 2))
	threads := make([]*seedThread, 0, len(threadSpecs))
	last := now
	for i, spec := range threadSpecs {
		t := &seedThread{Thread: core.Thread{ID: spec.id, Title: spec.title, IsGroup: spec.id != 0}}
		for _, p := range spec.members {
			t.Members = append(t.Members, people[p])
		}
		if !t.IsGroup {
			t.ID = core.ThreadID(t.Members[0].ID)
		}
		if t.Title == "" {
			t.Title = defaultTitle(t.Members)
		}

		last = last.Add(-time.Duration(rng.IntN(90)+i*i*20) * time.Minute)
		t.LastActivity = last
		t.Unread, t.Muted = spec.unread, spec.muted
		t.history = make([]core.Message, spec.messages)
		at := last
		for k := spec.messages - 1; k >= 0; k-- {
			m := core.Message{
				ID:          core.MessageID(fmt.Sprintf("mid.$fake%d.%d", i, k)),
				Thread:      t.ID,
				Sender:      me.ID,
				At:          at,
				ContentType: contentText,
			}
			// Unread threads end with a message from someone else.
			if rng.IntN(10) < 6 || (spec.unread && k == spec.messages-1) {
				m.Sender = t.Members[rng.IntN(len(t.Members))].ID
			}
			switch {
			case k%41 == 40:
				m.ContentType = contentReactionLog
			case k%67 == 66:
				m.ContentType, m.Label = contentSticker, "sticker"
			default:
				m.Text = lines[rng.IntN(len(lines))]
			}
			t.history[k] = m

			at = at.Add(-time.Duration(rng.IntN(600)+20) * time.Second)
			if rng.IntN(12) == 0 {
				at = at.Add(-time.Duration(rng.IntN(36)) * time.Hour)
			}
		}
		// No rng calls from here: more would change the messages above.
		for k := 3; k < len(t.history); k++ {
			m, to := &t.history[k], t.history[k-3]
			if k%19 == 18 && m.ContentType == contentText {
				s := samples[k/19%len(samples)]
				m.ContentType, m.Label, m.Text, m.Forwarded = s.ContentType, s.Label, s.Text, s.Forwarded
			}
			if k%23 == 22 && m.ContentType == contentText && to.ContentType != contentReactionLog {
				m.ReplyTo = quote(to)
			}
			if k%13 == 12 && m.ContentType != contentReactionLog {
				u := t.Members[k%len(t.Members)].ID
				if u == m.Sender {
					u = me.ID
				}
				m.Reactions = []core.Reaction{{User: u, Emoji: reactions[k%len(reactions)], ID: fmt.Sprintf("mid.$fakereaction%d.%d", i, k)}}
			}
		}
		// Member j has read all but the last j messages.
		t.ReadUpTo = make(map[core.UserID]time.Time)
		for j, u := range t.Members {
			t.ReadUpTo[u.ID] = t.history[max(0, len(t.history)-1-j)].At
		}
		threads = append(threads, t)
	}
	return append(threads, seedRequests(last)...)
}

// seedRequests returns a message request from each of the requesters, the
// newest an hour before last.
func seedRequests(last time.Time) []*seedThread {
	texts := []string{"hi! are you still selling the desk?", "hey, i think we met at the climbing gym"}
	threads := make([]*seedThread, len(requesters))
	for i, u := range requesters {
		last = last.Add(-time.Hour)
		id := core.ThreadID(u.ID)
		threads[i] = &seedThread{
			Thread: core.Thread{ID: id, Title: defaultTitle([]core.User{u}), Members: []core.User{u}, LastActivity: last,
				Unread: true, Request: true, ReadUpTo: map[core.UserID]time.Time{u.ID: last}},
			history: []core.Message{{ID: core.MessageID(fmt.Sprintf("mid.$fakerequest%d", i)), Thread: id, Sender: u.ID,
				At: last, ContentType: contentText, Text: texts[i]}},
		}
	}
	return threads
}

func quote(m core.Message) core.Quote {
	return core.Quote{ID: m.ID, Sender: m.Sender, Text: m.Text, Label: m.Label, ContentType: m.ContentType}
}

func defaultTitle(members []core.User) string {
	names := make([]string, len(members))
	for i, u := range members {
		names[i] = strings.Fields(u.Name)[0]
	}
	return strings.Join(names, ", ")
}
