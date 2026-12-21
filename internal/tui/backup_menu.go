/*
 * SPDX-FileCopyrightText: 2026 Luckfox Team
 *
 * SPDX-License-Identifier: Apache-2.0
 */

package tui

import (
	"strings"

	"luckfox-config/internal/backup"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
)

type backupMenu struct {
	appCtx       *AppContext
	options      []backup.BackupOption
	parts        listCursor
	mediaList    listCursor
	mediaOptions []string
	backingUp    bool
	progress     backup.Progress
	progressChan chan backup.Progress
	errChan      chan error
	err          error
	selectedPart *backup.BackupOption
	needMedia    bool // Whether we need to ask for media selection
	notice       string
	spinner      spinner.Model
}

func newBackupMenu(appCtx *AppContext) *backupMenu {
	m := &backupMenu{
		appCtx:       appCtx,
		mediaOptions: []string{"Local (/mnt)", "USB Disk (/mnt/udisk)", "SD Card (/mnt/sdcard)"},
		spinner:      newListSpinner(),
	}

	// Load partition options
	options, err := backup.GetBackupOptions()
	if err != nil {
		m.err = err
		m.options = []backup.BackupOption{}
	} else {
		m.options = options
	}
	m.parts.setItems(m.partitionItems())
	m.mediaList.setItems(m.mediaItems())

	return m
}

func (m *backupMenu) partitionItems() []listItem {
	items := make([]listItem, len(m.options))
	for i, opt := range m.options {
		items[i] = listItem{
			Label:    opt.DisplayLabel,
			Disabled: opt.BackupType == backup.BackupTypeUnsupported,
		}
	}
	return items
}

func (m *backupMenu) mediaItems() []listItem {
	items := make([]listItem, len(m.mediaOptions))
	for i, option := range m.mediaOptions {
		items[i] = listItem{Label: option}
	}
	return items
}

func (m *backupMenu) Init() tea.Cmd {
	return nil
}

type backupProgressMsg backup.Progress
type backupFinishedMsg struct{ err error }

func (m *backupMenu) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		if m.backingUp {
			var cmd tea.Cmd
			m.spinner, cmd = m.spinner.Update(msg)
			return m, cmd
		}

	case backupProgressMsg:
		m.progress = backup.Progress(msg)
		return m, m.waitForProgress()

	case backupFinishedMsg:
		m.backingUp = false
		m.err = msg.err
		if m.err == nil {
			m.progress.Message = "Backup completed successfully!"
			m.progress.Percentage = 100
		}
		return m, nil

	case tea.KeyMsg:
		if m.backingUp {
			return m, nil
		}

		// If we're in media selection mode
		if m.needMedia {
			return m.updateMediaSelection(msg)
		}

		// Main partition selection
		return m.updatePartitionSelection(msg)
	}
	return m, nil
}

func (m *backupMenu) updatePartitionSelection(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// Any key dismisses a previously shown notice.
	m.notice = ""

	m.parts.setItems(m.partitionItems())
	action, idx := m.parts.handleKey(msg.String())
	switch action {
	case listKeyBack:
		return m, NavigatePop()
	case listKeySelect, listKeyPick:
		m.selectPartition(idx)
	}
	return m, nil
}

func (m *backupMenu) selectPartition(idx int) {
	if idx < 0 || idx >= len(m.options) {
		return
	}
	opt := m.options[idx]
	if opt.BackupType == backup.BackupTypeUnsupported {
		m.notice = opt.DisplayLabel + " cannot be backed up"
		if opt.Reason != "" {
			m.notice += ": " + opt.Reason
		}
		return
	}

	m.selectedPart = &opt
	m.needMedia = true
	m.mediaList.moveTo(0)
}

func (m *backupMenu) updateMediaSelection(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	m.mediaList.setItems(m.mediaItems())
	action, idx := m.mediaList.handleKey(msg.String())
	switch action {
	case listKeyBack:
		// Go back to partition selection
		m.needMedia = false
		m.selectedPart = nil
		return m, nil
	case listKeySelect, listKeyPick:
		return m.startBackup(idx)
	}
	return m, nil
}

func (m *backupMenu) startBackup(mediaIdx int) (tea.Model, tea.Cmd) {
	if mediaIdx < 0 || mediaIdx >= len(m.mediaOptions) {
		return m, nil
	}

	m.backingUp = true
	m.needMedia = false
	m.err = nil
	m.progress = backup.Progress{Percentage: 0, Message: "Initializing..."}
	m.progressChan = make(chan backup.Progress)
	m.errChan = make(chan error, 1)

	var media backup.MediaClass
	switch mediaIdx {
	case 0:
		media = backup.Local
	case 1:
		media = backup.USBDisk
	case 2:
		media = backup.SDCard
	}

	part := m.selectedPart
	go func() {
		if part.BackupType == backup.BackupTypeExt4 {
			m.errChan <- backup.FilesystemBackup(part.Partition.Path, part.Partition.Name, media, m.progressChan)
		} else if part.BackupType == backup.BackupTypeDD {
			m.errChan <- backup.DDBackup(part.Partition.Path, media, m.progressChan)
		}
	}()

	return m, tea.Batch(m.spinner.Tick, m.waitForProgress(), m.waitForFinished())
}

func (m *backupMenu) waitForProgress() tea.Cmd {
	return func() tea.Msg {
		p, ok := <-m.progressChan
		if !ok {
			return nil
		}
		return backupProgressMsg(p)
	}
}

func (m *backupMenu) waitForFinished() tea.Cmd {
	return func() tea.Msg {
		err := <-m.errChan
		return backupFinishedMsg{err: err}
	}
}

func (m *backupMenu) View() string {
	if m.needMedia {
		return m.viewMediaSelection()
	}

	body := ""
	message := ""
	if m.backingUp {
		body = progressBlock(m.spinner.View(), int64(m.progress.Percentage), 100, m.progress.Message)
	} else {
		if len(m.options) == 0 {
			body = dimStyle.Render("No partitions found.")
		} else {
			m.parts.setItems(m.partitionItems())
			body = m.parts.renderRows()
		}

		var messages []string
		if m.err != nil {
			errText := strings.ReplaceAll(m.err.Error(), "\n", " | ")
			messages = append(messages, renderError(errText))
		} else if m.progress.Percentage == 100 {
			messages = append(messages, renderSuccess("Backup successful!"))
		}
		if m.notice != "" {
			messages = append(messages, renderError(m.notice))
		}
		message = strings.Join(messages, "\n")
	}

	return screen{
		title:   "Backup Partition",
		body:    body,
		message: message,
		help:    helpLine(helpKeys),
	}.render()
}

func (m *backupMenu) viewMediaSelection() string {
	var context []contextField
	if m.selectedPart != nil {
		context = append(context, contextField{
			label: "Partition",
			value: asciiFold(m.selectedPart.DisplayLabel),
		})
	}

	m.mediaList.setItems(m.mediaItems())
	return screen{
		title:   "Select Backup Destination",
		context: context,
		body:    m.mediaList.renderRows(),
		help:    helpLine(helpKeys),
	}.render()
}
