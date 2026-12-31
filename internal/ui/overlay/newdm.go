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
	"cmp"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"termeownal/internal/core"
	"termeownal/internal/ui/theme"
)

// searchWidth is the width of the new DM box's text, in cells.
const searchWidth = 44

// Search finds someone to message: the user types, the root model runs the
// search, and the results are shown to pick from.
type Search struct {
	query string
	// found holds the results for searched, which lags query while a
	// search runs.
	found    []core.User
	searched string
	err      string
	sel      int
}

// SearchResult is what a key did in the search box.
type SearchResult int

const (
	// SearchKept means the box stays open with the same query.
	SearchKept SearchResult = iota
	// SearchChanged means the query changed: search for Query.
	SearchChanged
	// SearchPicked means the user picked Picked.
	SearchPicked
	// SearchClosed means the user closed the box.
	SearchClosed
)

// Query is the text typed so far, without surrounding spaces.
func (s Search) Query() string { return strings.TrimSpace(s.query) }

// Picked is the person selected.
func (s Search) Picked() (core.User, bool) {
	if s.searched != s.Query() || s.sel >= len(s.found) {
		return core.User{}, false
	}
	return s.found[s.sel], true
}

// Update handles a key.
func (s Search) Update(k tea.KeyPressMsg) (Search, SearchResult) {
	switch k.String() {
	case "esc":
		return s, SearchClosed
	case "enter", "tab":
		if _, ok := s.Picked(); ok {
			return s, SearchPicked
		}
	case "up", "ctrl+p":
		s.sel = max(s.sel-1, 0)
	case "down", "ctrl+n":
		s.sel = min(s.sel+1, max(len(s.found)-1, 0))
	case "backspace":
		if r := []rune(s.query); len(r) > 0 {
			return s.setQuery(string(r[:len(r)-1]))
		}
	default:
		if k.Text != "" {
			return s.Paste(k.Text)
		}
	}
	return s, SearchKept
}

// Paste adds text to the query, on one line.
func (s Search) Paste(text string) (Search, SearchResult) {
	return s.setQuery(s.query + OneLine(text))
}

func (s Search) setQuery(q string) (Search, SearchResult) {
	before := s.Query()
	s.query = q
	if s.Query() == before {
		return s, SearchKept
	}
	if s.Query() == "" {
		s.found, s.searched, s.err, s.sel = nil, "", "", 0
	}
	return s, SearchChanged
}

// SetResults shows what a search for query found, or why it failed. It
// ignores a search for anything but the current query, which a later
// search will answer.
func (s Search) SetResults(query string, found []core.User, err string) Search {
	if query != s.Query() {
		return s
	}
	s.found, s.searched, s.err, s.sel = found, query, err, 0
	return s
}

// View draws the search box.
func (s Search) View() string {
	var b strings.Builder
	b.WriteString(theme.Title.Render("New message") + "\n\n")
	b.WriteString("To: " + ansi.TruncateLeft(s.query, max(ansi.StringWidth(s.query)-(searchWidth-5), 0), "…") + "█\n\n")
	switch {
	case s.Query() == "":
		b.WriteString(theme.Dim.Render("type a name or username") + "\n")
	case s.err != "" && s.searched == s.Query():
		b.WriteString(lipgloss.NewStyle().Foreground(theme.Error).Render(ansi.Truncate("! "+s.err, searchWidth, "…")) + "\n")
	case s.searched != s.Query():
		b.WriteString(theme.Dim.Render("searching…") + "\n")
	case len(s.found) == 0:
		b.WriteString(theme.Dim.Render("no one found") + "\n")
	default:
		for i, u := range s.found {
			line := ansi.Truncate(" "+userLine(u), searchWidth-1, "…") + " "
			if i == s.sel {
				line = theme.Banner.Render(ansi.Strip(line))
			}
			b.WriteString(line + "\n")
		}
	}
	b.WriteString("\n" + theme.Dim.Render("↑↓ choose · Enter open · Esc cancel"))
	return theme.FocusedPane.Width(searchWidth+6).Padding(1, 2).Render(b.String())
}

// userLine is a person's name, then their username.
func userLine(u core.User) string {
	line := cmp.Or(u.Name, u.Username)
	if u.Name != "" && u.Username != "" {
		line += theme.Dim.Render(" @" + u.Username)
	}
	return line
}

// OneLine turns the control characters in pasted text into spaces.
func OneLine(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
}
