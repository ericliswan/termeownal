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

package overlay

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"termeownal/internal/core"
	"termeownal/internal/ui/theme"
)

// membersWidth is the width of the member list's text, in cells.
const membersWidth = 44

// Members is the list of a thread's members and me, from row top, in a box
// at most h high. MembersTop limits top.
func Members(members []core.User, me core.User, top, h int) string {
	rows := make([]string, 0, len(members)+1)
	for _, u := range members {
		rows = append(rows, userLine(u))
	}
	rows = append(rows, userLine(me)+theme.Dim.Render(" (you)"))

	var b strings.Builder
	b.WriteString(theme.Title.Render(fmt.Sprintf("Members (%d)", len(rows))) + "\n\n")
	shown := membersShown(h)
	top = min(top, MembersTop(len(members), h))
	for _, r := range rows[top:min(top+shown, len(rows))] {
		b.WriteString(ansi.Truncate(r, membersWidth, "…") + "\n")
	}
	keys := "Esc to close"
	if len(rows) > shown {
		keys = "↑↓ scroll · " + keys
	}
	b.WriteString("\n" + theme.Dim.Render(keys))
	return theme.FocusedPane.Width(membersWidth+6).Padding(1, 2).Render(b.String())
}

// MembersTop is the furthest a list of n members and the user scrolls in a
// box at most h high.
func MembersTop(n, h int) int { return max(n+1-membersShown(h), 0) }

// membersShown is how many rows fit: the border, padding, title and keys
// take 8 lines.
func membersShown(h int) int { return max(h-8, 1) }
