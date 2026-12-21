/*
 * SPDX-FileCopyrightText: 2026 Luckfox Team
 *
 * SPDX-License-Identifier: Apache-2.0
 */

package tui

import (
	"fmt"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
)

// MenuItem represents a single entry in a list menu.
// A Disabled entry stays visible (rendered dim) but cannot be selected.
type MenuItem struct {
	Label    string
	Value    string
	Desc     string
	Disabled bool
}

// ListMenuModel is a reusable arrow-key list selection component.
type ListMenuModel struct {
	title        string
	items        []MenuItem
	list         listCursor
	onSelect     func(item MenuItem) tea.Cmd
	refreshItems func() []MenuItem
	message      string // status/error message
	isError      bool
	isLoading    bool
	spinner      spinner.Model
}

// NewListMenu creates a menu with the given items and selection callback.
func NewListMenu(title string, items []MenuItem, onSelect func(MenuItem) tea.Cmd) ListMenuModel {
	m := ListMenuModel{
		title:    title,
		items:    items,
		onSelect: onSelect,
		spinner:  newListSpinner(),
	}
	m.syncList()
	return m
}

// Call syncList whenever the item slice changes.
func (m *ListMenuModel) syncList() {
	items := make([]listItem, len(m.items))
	for i, item := range m.items {
		items[i] = listItem{Label: item.Label, Desc: item.Desc, Disabled: item.Disabled}
	}
	m.list.setItems(items)
}

// WithRefresh sets a function to re-generate items, called when receiving StatusMsg.
func (m ListMenuModel) WithRefresh(f func() []MenuItem) ListMenuModel {
	m.refreshItems = f
	return m
}

func (m ListMenuModel) Init() tea.Cmd { return nil }

func (m ListMenuModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if m.isLoading {
			var cmd tea.Cmd
			m.spinner, cmd = m.spinner.Update(msg)
			return m, cmd
		}
	case WorkMsg:
		m.isLoading = true
		m.message = msg.Text
		m.isError = false
		if m.refreshItems != nil {
			m.items = m.refreshItems()
		}
		m.syncList()
		return m, tea.Batch(m.spinner.Tick, msg.Work)
	case LoadingMsg:
		m.isLoading = true
		m.message = msg.Text
		m.isError = false
		if m.refreshItems != nil {
			m.items = m.refreshItems()
		}
		m.syncList()
		cmds := []tea.Cmd{m.spinner.Tick}
		if msg.Duration > 0 {
			cmds = append(cmds, tea.Tick(msg.Duration, func(t time.Time) tea.Msg {
				return DoneLoadingMsg{Text: msg.Text, PopCount: msg.PopCount}
			}))
		}
		return m, tea.Batch(cmds...)
	case tea.KeyMsg:
		if m.isLoading {
			return m, nil
		}
		m.syncList()
		action, idx := m.list.handleKey(msg.String())
		switch action {
		case listKeyBack:
			return m, NavigatePop()
		case listKeySelect, listKeyPick:
			if m.onSelect != nil && idx >= 0 && idx < len(m.items) {
				if m.blocked(idx) {
					return m, nil
				}
				return m, m.onSelect(m.items[idx])
			}
		}
	case StatusMsg:
		m.isLoading = false
		m.message = msg.Text
		m.isError = msg.IsError
		if m.refreshItems != nil {
			m.items = m.refreshItems()
		}
		m.syncList()
	}
	return m, nil
}

// blocked reports whether the entry at idx is not selectable, in which case it
// also records why in the status line. Disabled entries are rendered dim and
// ignore Enter/number/letter selection.
func (m *ListMenuModel) blocked(idx int) bool {
	if idx < 0 || idx >= len(m.items) || !m.items[idx].Disabled {
		return false
	}
	m.message = fmt.Sprintf("%s is used by the system and cannot be changed here", m.items[idx].Label)
	m.isError = true
	return true
}

func (m ListMenuModel) View() string {
	m.syncList()
	message := ""
	if m.message != "" {
		if m.isLoading {
			message = spinnerLine(m.spinner.View(), m.message)
		} else if m.isError {
			message = renderError(m.message)
		} else {
			message = renderSuccess(m.message)
		}
	}
	return screen{
		title:   m.title,
		body:    m.list.renderRows(),
		message: message,
		help:    helpLine(helpKeys),
	}.render()
}

// SetMessage sets a status message on the menu.
func (m *ListMenuModel) SetMessage(text string, isErr bool) {
	m.message = text
	m.isError = isErr
}
