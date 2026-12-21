/*
 * SPDX-FileCopyrightText: 2026 Luckfox Team
 *
 * SPDX-License-Identifier: Apache-2.0
 */

package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/spinner"
)

type listItem struct {
	Label    string
	Desc     string
	Disabled bool
}

type listKeyAction int

const (
	listKeyNone listKeyAction = iota
	listKeyUp
	listKeyDown
	listKeySelect
	listKeyBack
	listKeyPick
)

// listCursor owns the cursor, key mapping and row rendering shared by every
// list-based screen (ListMenuModel, otaMenu, backupMenu).
type listCursor struct {
	items  []listItem
	cursor int
}

func (l *listCursor) setItems(items []listItem) {
	l.items = items
	l.clamp()
}

func (l *listCursor) count() int {
	return len(l.items)
}

func (l *listCursor) clamp() {
	if l.cursor >= len(l.items) {
		l.cursor = len(l.items) - 1
	}
	if l.cursor < 0 {
		l.cursor = 0
	}
}

func (l *listCursor) moveTo(idx int) {
	l.cursor = idx
	l.clamp()
}

// handleKey maps a key string to a list action. For listKeySelect and
// listKeyPick the returned index is the target item; the cursor is moved
// accordingly.
func (l *listCursor) handleKey(key string) (listKeyAction, int) {
	switch key {
	case "up", "k":
		if l.cursor > 0 {
			l.cursor--
		}
		return listKeyUp, l.cursor
	case "down", "j":
		if l.cursor < len(l.items)-1 {
			l.cursor++
		}
		return listKeyDown, l.cursor
	case "left", "h", "esc", "q":
		return listKeyBack, l.cursor
	case "right", "l", "enter", " ":
		if len(l.items) == 0 {
			return listKeyNone, l.cursor
		}
		return listKeySelect, l.cursor
	}
	if idx := selectionIndex(key); idx >= 0 && idx < len(l.items) {
		l.cursor = idx
		return listKeyPick, idx
	}
	return listKeyNone, l.cursor
}

func (l *listCursor) renderRows() string {
	var sb strings.Builder
	for i, item := range l.items {
		cursor := "  "
		style := normalStyle
		if i == l.cursor {
			cursor = "> "
			style = selectedStyle
		}
		label := asciiFold(item.Label)
		if item.Disabled {
			style = dimStyle
			label += " [disabled]"
		}
		line := fmt.Sprintf("%s %s %s", cursor, indexLabel(i), label)
		if item.Desc != "" {
			line += dimStyle.Render("  " + asciiFold(item.Desc))
		}
		sb.WriteString(style.Render(line))
		sb.WriteByte('\n')
	}
	return sb.String()
}

// selectionIndex returns -1 when key is not a selection key.
func selectionIndex(key string) int {
	if len(key) != 1 {
		return -1
	}
	c := key[0]
	if c >= '1' && c <= '9' {
		return int(c - '1')
	}
	if c >= 'a' && c <= 'z' {
		// Letters used for navigation or quitting are not selection keys.
		switch c {
		case 'h', 'j', 'k', 'l', 'q':
			return -1
		}
		return int(c-'a') + 9
	}
	return -1
}

func indexLabel(i int) string {
	if i < 9 {
		return fmt.Sprintf("%d.", i+1)
	}
	if i < 35 {
		c := rune('a' + (i - 9))
		switch c {
		case 'h', 'j', 'k', 'l', 'q':
			return "  "
		}
		return string(c) + "."
	}
	return "  "
}

func newListSpinner() spinner.Model {
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = successStyle
	return sp
}
