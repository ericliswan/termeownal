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
	"testing"

	tea "charm.land/bubbletea/v2"

	"termeownal/internal/core"
)

func typeText(s Search, text string) (Search, SearchResult) {
	var res SearchResult
	for _, r := range text {
		s, res = s.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	return s, res
}

func TestSearchQuery(t *testing.T) {
	s, res := typeText(Search{}, "ゆき")
	if res != SearchChanged || s.Query() != "ゆき" {
		t.Fatalf("query %q, result %d", s.Query(), res)
	}
	s, res = s.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	if res != SearchChanged || s.Query() != "ゆ" {
		t.Errorf("after backspace: %q, %d", s.Query(), res)
	}
	// Spaces at either end don't change what's searched.
	if _, res = typeText(s, " "); res != SearchKept {
		t.Errorf("trailing space: result %d", res)
	}
	if s, _ = s.Paste("\x1b[31m\tx"); s.Query() != "ゆ [31m x" {
		t.Errorf("pasted control characters: %q", s.Query())
	}
}

func TestSearchPicksOnlyCurrentResults(t *testing.T) {
	ann := core.User{ID: 1, Username: "ann"}
	bea := core.User{ID: 2, Username: "bea", Name: "Bea"}
	s, _ := typeText(Search{}, "a")
	if _, res := s.Update(tea.KeyPressMsg{Code: tea.KeyEnter}); res != SearchKept {
		t.Fatalf("picked before results: %d", res)
	}
	s = s.SetResults("a", []core.User{ann, bea}, "")
	s, _ = s.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	s, _ = s.Update(tea.KeyPressMsg{Code: tea.KeyDown}) // stays on the last
	if s, res := s.Update(tea.KeyPressMsg{Code: tea.KeyEnter}); res != SearchPicked {
		t.Fatalf("result %d", res)
	} else if u, _ := s.Picked(); u != bea {
		t.Fatalf("picked %+v", u)
	}

	// Once the query changes, the old results can't be picked, and late
	// results for an old query are ignored.
	s, _ = typeText(s, "n")
	s = s.SetResults("a", []core.User{ann}, "")
	if _, ok := s.Picked(); ok {
		t.Error("picked a result for an old query")
	}
	if _, res := s.Update(tea.KeyPressMsg{Code: tea.KeyEscape}); res != SearchClosed {
		t.Errorf("Esc: %d", res)
	}
}
