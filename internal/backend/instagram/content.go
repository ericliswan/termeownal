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
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.mau.fi/mautrix-meta/pkg/instameow/slidetypes"
	"go.mau.fi/mautrix-meta/pkg/messagix/table"
)

// describe returns a message's text and a label for the part that isn't
// text, e.g. "photo" (core.Message.Label). Both are empty when the response
// left the content out, as some do for quoted messages.
//
// Both can hold what users wrote, so neither is ever logged.
func describe(m *slidetypes.Message) (text, label string) {
	text = m.TextBody
	switch c := m.Content.Content.(type) {
	case nil:
	case *slidetypes.MessageContentText:
		text = cmp.Or(text, c.TextBody)
	case *slidetypes.MessageContentAIRichResponse:
		text = cmp.Or(text, c.UnifiedResponse)
	case *slidetypes.MessageContentAISearchResponse:
		text = cmp.Or(text, c.MessageTextBody)
	case *slidetypes.MessageContentAdminText:
		// a label, not text: the sender didn't type it and cant edit it
		var b strings.Builder
		for _, f := range c.TextFragments {
			b.WriteString(f.Plaintext)
		}
		text, label = "", cmp.Or(b.String(), text, m.IGDSnippet)
	case *slidetypes.MessageContentImage:
		label = count(max(len(c.Attachments), 1), "photo")
	case *slidetypes.MessageContentVideo:
		if len(c.Videos) == 1 {
			label = withDuration("video", videoDuration(c.Videos[0]))
		} else {
			label = count(max(len(c.Videos), 1), "video")
		}
	case *slidetypes.MessageContentMultiMedia:
		label = multiMediaLabel(c.Attachments)
	case *slidetypes.MessageContentRavenImage:
		label = ravenLabel(c.ViewMode, "photo")
	case *slidetypes.MessageContentRavenVideo:
		label = ravenLabel(c.ViewMode, "video")
	case *slidetypes.MessageContentAudio:
		var d time.Duration
		for _, a := range c.AudioAttachments {
			if a != nil {
				d += time.Duration(a.PlayableDurationMS) * time.Millisecond
			}
		}
		label = withDuration("voice", d)
	case *slidetypes.MessageContentAnimatedMedia:
		label = "gif"
		if len(c.AnimatedMedia) > 0 && c.AnimatedMedia[0] != nil && c.AnimatedMedia[0].IsSticker {
			label = "sticker"
		}
	case *slidetypes.MessageContentSticker:
		label = "sticker"
	case *slidetypes.MessageContentMusicSticker:
		label = "song"
		if t := c.AudioTrack.Title; t != "" {
			label += " " + t
			if a := c.AudioTrack.DisplayArtist; a != "" {
				label += " by " + a
			}
		}
	case *slidetypes.MessageContentXMA:
		text = cmp.Or(text, c.XMATextBody)
		var known bool
		label, known = shareLabel(c.XMA)
		// a message with a link in it is text too, and the share is only
		// the link's preview
		if text != "" && !known && (c.XMA == nil || c.XMA.TargetID == "") {
			label = ""
		}
	default:
		if t := cmp.Or(m.ContentType, m.Content.TypeName); t != "" && text == "" {
			label = "unsupported: " + t
		}
	}
	return text, label
}

// count is "photo" for one and "3 photos" for more.
func count(n int, noun string) string {
	if n == 1 {
		return noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func multiMediaLabel(as []*slidetypes.Attachment) string {
	var photos, videos, others int
	for _, a := range as {
		switch {
		case a != nil && a.AttachmentType == int(table.AttachmentTypeImage):
			photos++
		case a != nil && a.AttachmentType == int(table.AttachmentTypeVideo):
			videos++
		default:
			others++
		}
	}
	switch {
	case others > 0 || len(as) == 0:
		return "photos and videos"
	case videos == 0:
		return count(photos, "photo")
	case photos == 0:
		return count(videos, "video")
	}
	number := func(n int, noun string) string {
		if n == 1 {
			return "1 " + noun
		}
		return count(n, noun)
	}
	return number(photos, "photo") + ", " + number(videos, "video")
}

func ravenLabel(mode slidetypes.RavenViewMode, noun string) string {
	switch mode {
	case slidetypes.RavenViewModeKeepInChat:
		return noun
	case slidetypes.RavenViewModeViewTwice:
		return "view-twice " + noun
	default:
		return "view-once " + noun
	}
}

// withDuration adds d as m:ss, or nothing if it isn't known.
func withDuration(noun string, d time.Duration) string {
	if d <= 0 {
		return noun
	}
	// a clip under half a second still reads better as 0:01 than 0:00
	s := max(int(d.Round(time.Second)/time.Second), 1)
	return fmt.Sprintf("%s %d:%02d", noun, s/60, s%60)
}

var dashDuration = regexp.MustCompile(`mediaPresentationDuration="PT([0-9.HMS]+)"`)

// videoDuration reads a video's length from its DASH manifest, the only
// place it appears. It's 0 if there's none.
func videoDuration(a *slidetypes.Attachment) time.Duration {
	if a == nil {
		return 0
	}
	m := dashDuration.FindStringSubmatch(a.DashManifest)
	if m == nil {
		return 0
	}
	// PT0H1M2.5S is a Go duration once its lowercase
	d, err := time.ParseDuration(strings.ToLower(m[1]))
	if err != nil {
		return 0
	}
	return d
}

// usernamePattern is what a username looks like. A share's header can also
// be a display name or a headline, which don't get an @.
var usernamePattern = regexp.MustCompile(`^[a-z0-9._]{1,30}$`)

// notProfiles are instagram.com pages whose path looks like a username.
var notProfiles = []string{"accounts", "direct", "explore", "p", "reel", "reels", "stories"}

// shareLabel names a shared post, reel, story, profile or link by its URL.
// known reports whether it's one of Instagram's own, not a link or a guess.
func shareLabel(x *slidetypes.XMAContent) (label string, known bool) {
	if x == nil {
		return "share", false
	}
	target := x.TargetURL
	for _, b := range x.CTAButtons {
		if target == "" && b != nil {
			target = b.ActionURL
		}
	}
	fallback := "share"
	if t := cmp.Or(x.TitleText, x.HeaderTitleText); t != "" {
		fallback += ": " + t
	}
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		return fallback, false
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	// links out go through a redirect page
	if host == "l.instagram.com" || host == "l.facebook.com" {
		if to, err := url.Parse(u.Query().Get("u")); err == nil && to.Host != "" {
			u, host = to, strings.TrimPrefix(strings.ToLower(to.Hostname()), "www.")
		}
	}
	if host != "instagram.com" {
		return "link " + host, false
	}

	by := func(noun, name string) (string, bool) {
		name = strings.TrimPrefix(name, "@")
		if !usernamePattern.MatchString(name) {
			return noun, true
		}
		return noun + " by @" + name, true
	}
	path := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(path) >= 2 && path[0] == "stories" {
		if path[1] == "highlights" {
			return by("story highlight", x.HeaderTitleText)
		}
		return by("story", path[1])
	}
	// posts and reels can have the author's name in front: /<user>/p/<code>
	for _, i := range []int{0, 1} {
		if len(path) != i+2 {
			continue
		}
		switch path[i] {
		case "reel", "reels":
			return by("reel", x.HeaderTitleText)
		case "p", "tv":
			return by("post", x.HeaderTitleText)
		}
	}
	if len(path) == 1 && usernamePattern.MatchString(path[0]) && !slices.Contains(notProfiles, path[0]) {
		return "profile @" + path[0], true
	}
	return fallback, false
}
