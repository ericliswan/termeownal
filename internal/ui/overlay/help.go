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

// Package overlay draws boxes shown on top of the main screen.
package overlay

import (
	"strings"

	"charm.land/lipgloss/v2"

	"termeownal/internal/ui/theme"
)

var helpKeys = [][2]string{
	{"Tab / Shift+Tab", "move focus"},
	{"j k ↑ ↓", "move; select a message"},
	{"Enter", "open thread / send"},
	{"Alt+Enter", "new line in message"},
	{":heart:", "emoji; after :he, Tab or Enter picks"},
	{"g / G", "top / bottom"},
	{"PgUp", "page up; at the top, load older"},
	{"r", "reply to the message, or resend if it failed"},
	{"e", "react to the message"},
	{"E / d", "edit / unsend your message"},
	{"m", "in the thread list, mute or unmute the thread"},
	{"/", "filter the thread list by name"},
	{"M", "show who's in the thread"},
	{"R / a", "show message requests / accept one"},
	{"Ctrl+N", "new message: search for someone"},
	{"Esc", "cancel the reply or edit, or back to the thread list"},
	{"?", "this help"},
	{"Ctrl+C", "quit"},
}

// Help is the key reference box. It leaves out its blank lines when it would
// be over h high.
func Help(h int) string {
	gap, pad := "\n", 1
	if len(helpKeys)+8 > h {
		gap, pad = "", 0
	}
	var b strings.Builder
	b.WriteString(theme.Title.Render("Keys") + "\n" + gap)
	for _, k := range helpKeys {
		b.WriteString(theme.Bold.Render(lipgloss.PlaceHorizontal(18, lipgloss.Left, k[0])) + k[1] + "\n")
	}
	b.WriteString(gap + theme.Dim.Render("Esc or ? to close"))
	return theme.FocusedPane.Padding(pad, 2).Render(b.String())
}

// Center draws box over the middle of background, which is w×h cells.
func Center(background, box string, w, h int) string {
	x := max((w-lipgloss.Width(box))/2, 0)
	y := max((h-lipgloss.Height(box))/2, 0)
	return lipgloss.NewCompositor(
		lipgloss.NewLayer(background),
		lipgloss.NewLayer(box).X(x).Y(y).Z(1),
	).Render()
}
