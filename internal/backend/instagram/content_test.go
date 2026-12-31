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
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"go.mau.fi/mautrix-meta/pkg/instameow/slidetypes"

	"termeownal/internal/core"
)

// parseMessage decodes a message from JSON shaped like Instagram's.
func parseMessage(t *testing.T, data string) *slidetypes.Message {
	t.Helper()
	var m slidetypes.Message
	if err := json.Unmarshal([]byte(data), &m); err != nil {
		t.Fatal(err)
	}
	return &m
}

func TestDescribe(t *testing.T) {
	// 2 is an image and 4 a video in attachment_type
	tests := []struct {
		name, msg   string
		text, label string
	}{
		{"no content", `{"text_body":"hi"}`, "hi", ""},
		{"nothing at all", `{"content_type":"IMAGE"}`, "", ""},
		{"text", `{"text_body":"hi","content":{"__typename":"SlideMessageText"}}`, "hi", ""},
		{"photo", `{"content":{"__typename":"SlideMessageImageContent","attachments":[{}]}}`, "", "photo"},
		{"photo without attachments", `{"content":{"__typename":"SlideMessageImageContent"}}`, "", "photo"},
		{"photos", `{"content":{"__typename":"SlideMessageImageContent","attachments":[{},{},{}]}}`, "", "3 photos"},
		{"photo with text", `{"text_body":"look","content":{"__typename":"SlideMessageImageContent","attachments":[{}]}}`, "look", "photo"},
		{"video", `{"content":{"__typename":"SlideMessageVideosContent","videos":[{"dash_manifest":"<MPD mediaPresentationDuration=\"PT0H1M2.4S\">"}]}}`, "", "video 1:02"},
		{"video of unknown length", `{"content":{"__typename":"SlideMessageVideosContent","videos":[{"dash_manifest":"<MPD mediaPresentationDuration=\"PT..S\">"}]}}`, "", "video"},
		{"null video", `{"content":{"__typename":"SlideMessageVideosContent","videos":[null]}}`, "", "video"},
		{"videos", `{"content":{"__typename":"SlideMessageVideosContent","videos":[{},{}]}}`, "", "2 videos"},
		{"mixed media", `{"content":{"__typename":"SlideMessageMultiMediaContent","ordered_photo_video_attachments":[{"attachment_type":2},{"attachment_type":4},{"attachment_type":2}]}}`, "", "2 photos, 1 video"},
		{"unknown media", `{"content":{"__typename":"SlideMessageMultiMediaContent","ordered_photo_video_attachments":[{"attachment_type":2},null]}}`, "", "photos and videos"},
		{"view-once photo", `{"content":{"__typename":"SlideMessageRavenImageContent","view_mode":0}}`, "", "view-once photo"},
		{"view-twice video", `{"content":{"__typename":"SlideMessageRavenVideoContent","view_mode":1}}`, "", "view-twice video"},
		{"kept photo", `{"content":{"__typename":"SlideMessageRavenImageContent","view_mode":2}}`, "", "photo"},
		{"voice", `{"content":{"__typename":"SlideMessageAudiosContent","audio_attachments":[{"playable_duration_ms":7600}]}}`, "", "voice 0:08"},
		{"short voice", `{"content":{"__typename":"SlideMessageAudiosContent","audio_attachments":[{"playable_duration_ms":200}]}}`, "", "voice 0:01"},
		{"voice of unknown length", `{"content":{"__typename":"SlideMessageAudiosContent","audio_attachments":[null]}}`, "", "voice"},
		{"gif", `{"content":{"__typename":"SlideMessageAnimatedMediaContent","animated_media":[{}]}}`, "", "gif"},
		{"animated sticker", `{"content":{"__typename":"SlideMessageAnimatedMediaContent","animated_media":[{"is_sticker":true}]}}`, "", "sticker"},
		{"sticker", `{"content":{"__typename":"SlideMessageStoreStickerContent"}}`, "", "sticker"},
		{"song", `{"content":{"__typename":"SlideMessageMusicStickerXMAContent","audio_track":{"title":"Placeholder","display_artist":"Example"}}}`, "", "song Placeholder by Example"},
		{"admin text", `{"text_body":"x","content":{"__typename":"SlideMessageAdminText","text_fragments":[{"plaintext":"alice.example "},{"plaintext":"named the group"}]}}`, "", "alice.example named the group"},
		{"share", `{"text_body":"this","content":{"__typename":"SlideMessageXMAContent","xma":{"target_url":"https://www.instagram.com/reel/X1/","header_title_text":"bob.example"}}}`, "this", "reel by @bob.example"},
		{"text with a link", `{"content":{"__typename":"SlideMessageXMAContent","xma_text_body":"see https://example.com","xma":{"target_url":"https://example.com"}}}`, "see https://example.com", ""},
		{"null share", `{"content":{"__typename":"SlideMessageXMAContent","xma":null}}`, "", "share"},
		{"unknown", `{"content_type":"SOMETHING_NEW","content":{"__typename":"SlideMessageNew"}}`, "", "unsupported: SOMETHING_NEW"},
		{"unknown with text", `{"text_body":"hi","content_type":"SOMETHING_NEW","content":{"__typename":"SlideMessageNew"}}`, "hi", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, label := describe(parseMessage(t, tt.msg))
			if text != tt.text || label != tt.label {
				t.Errorf("describe = %q, %q, want %q, %q", text, label, tt.text, tt.label)
			}
		})
	}
}

func TestShareLabel(t *testing.T) {
	tests := []struct {
		url, header, want string
		known             bool
	}{
		{"https://www.instagram.com/reel/X1/?id=1", "bob.example", "reel by @bob.example", true},
		{"https://www.instagram.com/bob.example/reel/X1/", "bob.example", "reel by @bob.example", true},
		{"https://www.instagram.com/p/X1/", "@bob.example", "post by @bob.example", true},
		{"https://www.instagram.com/p/X1/", "Bob Example", "post", true},
		{"https://www.instagram.com/stories/bob.example/1/", "", "story by @bob.example", true},
		{"https://www.instagram.com/stories/highlights/1/", "", "story highlight", true},
		{"https://www.instagram.com/bob.example/", "Bob", "profile @bob.example", true},
		{"https://www.instagram.com/explore/", "Explore", "share: Explore", false},
		{"https://www.instagram.com/", "", "share", false},
		{"https://www.example.com/a?token=x", "News", "link example.com", false},
		{"https://l.instagram.com/?u=https%3A%2F%2Fexample.com%2Fa&e=x", "", "link example.com", false},
		{"https://instagram.com.example.com/p/X1/", "bob.example", "link instagram.com.example.com", false},
		{"", "Bob Example", "share: Bob Example", false},
		{"%zz", "", "share", false},
	}
	for _, tt := range tests {
		got, known := shareLabel(&slidetypes.XMAContent{TargetURL: tt.url, HeaderTitleText: tt.header})
		if got != tt.want || known != tt.known {
			t.Errorf("shareLabel(%q, %q) = %q, %v, want %q, %v", tt.url, tt.header, got, known, tt.want, tt.known)
		}
	}
	button := &slidetypes.XMAContent{CTAButtons: []*slidetypes.CTAButton{nil, {ActionURL: "https://www.instagram.com/p/X1/"}}}
	if got, _ := shareLabel(button); got != "post" {
		t.Errorf("share with only a button = %q, want post", got)
	}
}

func TestConvertLabels(t *testing.T) {
	var log bytes.Buffer
	got, ok := convertMessage(parseMessage(t, `{
		"id":"mid.$x","content_type":"MEDIA_SHARE","igd_is_forwarded":true,
		"content":{"__typename":"SlideMessageXMAContent","xma_text_body":"secret caption",
			"xma":{"target_url":"https://www.instagram.com/p/X1/","header_title_text":"bob.example"}},
		"replied_to_message_id":"mid.$q",
		"replied_to_message":{"id":"mid.$q","content_type":"IMAGE","content":{"__typename":"SlideMessageImageContent","attachments":[{}]}}
	}`), 1, zerolog.New(&log))
	if !ok || got.Label != "post by @bob.example" || got.Text != "secret caption" || !got.Forwarded {
		t.Errorf("message = %+v, ok = %v", got, ok)
	}
	if want := (core.Quote{ID: "mid.$q", Label: "photo", ContentType: "IMAGE"}); got.ReplyTo != want {
		t.Errorf("ReplyTo = %+v, want %+v", got.ReplyTo, want)
	}
	for _, s := range []string{"secret", "bob.example"} {
		if strings.Contains(log.String(), s) {
			t.Errorf("log has %q: %s", s, log.String())
		}
	}

	reaction := parseMessage(t, `{"id":"mid.$x","content":{"__typename":"SlideMessageAdminText","is_reaction_action_log":true}}`)
	if _, ok := convertMessage(reaction, 1, zerolog.Nop()); ok {
		t.Error("a reaction log entry was converted")
	}
}
