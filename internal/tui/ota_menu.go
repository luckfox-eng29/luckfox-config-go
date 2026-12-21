/*
 * SPDX-FileCopyrightText: 2026 Luckfox Team
 *
 * SPDX-License-Identifier: Apache-2.0
 */

package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"luckfox-config/internal/ota"
	"luckfox-config/internal/version"
)

type otaOperation uint8

const (
	otaIdle otaOperation = iota
	otaChecking
	otaDownloading
	otaInstalling
)

type otaNoticeKind uint8

const (
	otaNoticeInfo otaNoticeKind = iota
	otaNoticeCheckFailed
	otaNoticeOperationFailed
	otaNoticeSuccess
)

type otaSession struct {
	probeDisk   func(context.Context) (string, error)
	diskVersion string
	diskUnknown bool
	current     string
	parent      context.Context
	check       func(context.Context) (ota.CheckResult, error)
	download    func(context.Context, ota.Manifest, func(ota.DownloadProgress)) (*ota.StagedRelease, error)
	install     func(context.Context, *ota.StagedRelease) (ota.InstallResult, error)
	result      *ota.CheckResult
	staged      *ota.StagedRelease
	installed   *ota.InstallResult
	progress    ota.DownloadProgress
	notice      string
	operation   otaOperation
	noticeKind  otaNoticeKind
	cancel      context.CancelFunc
	requestID   uint64
}

type otaFinishedMsg struct {
	id     uint64
	result ota.CheckResult
	err    error
}

type otaBackMsg struct{}

func newOTASession(parent context.Context) *otaSession {
	if parent == nil {
		parent = context.Background()
	}
	cfg := ota.DefaultConfig()
	updater := ota.NewUpdater(cfg)
	session := &otaSession{
		probeDisk: updater.InstalledVersion,
		current:   version.Version,
		parent:    parent,
		check:     updater.Check,
		download:  updater.Download,
		install:   updater.Install,
	}
	if msg, err := cfg.Reconcile(); err != nil {
		session.setNotice(otaNoticeInfo, "Cannot reconcile OTA records: "+err.Error())
	} else if msg != "" {
		session.setNotice(otaNoticeInfo, msg)
	}
	return session
}

func (s *otaSession) setNotice(kind otaNoticeKind, text string) {
	s.noticeKind, s.notice = kind, text
}

func (s *otaSession) beginCheck() tea.Cmd {
	if s.busy() || s.restartRequired() {
		return nil
	}
	s.cancelDownload()
	s.requestID++
	id := s.requestID
	ctx, cancel := context.WithCancel(s.parent)
	s.cancel = cancel
	s.operation = otaChecking
	s.result = nil
	s.setNotice(otaNoticeInfo, "Checking for updates...")
	check := s.check
	return func() tea.Msg {
		result, err := check(ctx)
		return otaFinishedMsg{id: id, result: result, err: err}
	}
}

func (s *otaSession) cancelCheck() {
	if s.mutating() {
		return
	}
	s.cancelDownload()
	if s.operation != otaChecking {
		return
	}
	s.cancel()
	s.cancel = nil
	s.operation = otaIdle
	s.requestID++
	s.result = nil
	s.setNotice(otaNoticeInfo, "Check cancelled.")
}

func (s *otaSession) finish(msg otaFinishedMsg) bool {
	if s.operation != otaChecking || msg.id != s.requestID {
		return false
	}
	s.cancel()
	s.cancel = nil
	s.operation = otaIdle
	if msg.err != nil {
		s.result = nil
		switch {
		case errors.Is(msg.err, context.Canceled):
			s.setNotice(otaNoticeInfo, "Check cancelled.")
		case errors.Is(msg.err, ota.ErrUnknownCurrentVersion):
			s.setNotice(otaNoticeInfo, "Development build: no comparable release version. Build with VERSION=vX.Y.Z before checking.")
		default:
			s.setNotice(otaNoticeCheckFailed, "Check failed: "+msg.err.Error())
		}
		return true
	}
	result := msg.result
	s.result = &result
	switch result.Status {
	case ota.UpdateAvailable:
		s.setNotice(otaNoticeInfo, "New version available.")
	case ota.UpToDate:
		s.setNotice(otaNoticeInfo, "Already up to date.")
	case ota.LocalNewer:
		s.setNotice(otaNoticeInfo, "Installed version is newer than the published release.")
	default:
		s.setNotice(otaNoticeInfo, "Check completed.")
	}
	return true
}

type otaDownloadedMsg struct {
	id    uint64
	stage *ota.StagedRelease
	err   error
}

type otaProgressMsg struct {
	id       uint64
	progress ota.DownloadProgress
	updates  <-chan ota.DownloadProgress
}

func waitOTAProgress(id uint64, updates <-chan ota.DownloadProgress) tea.Cmd {
	return func() tea.Msg {
		p, ok := <-updates
		if !ok {
			return nil
		}
		return otaProgressMsg{id: id, progress: p, updates: updates}
	}
}

func (s *otaSession) beginDownload() (tea.Cmd, tea.Cmd) {
	if !s.canUpdate() {
		return nil, nil
	}
	s.cancelDownload()
	s.requestID++
	id := s.requestID
	ctx, cancel := context.WithCancel(s.parent)
	s.cancel = cancel
	s.operation = otaDownloading
	s.progress = ota.DownloadProgress{Stage: "downloading", Total: s.result.Release.Size}
	s.setNotice(otaNoticeInfo, "Downloading selected release...")
	updates := make(chan ota.DownloadProgress, 1)
	release := s.result.Release
	download := s.download
	work := func() tea.Msg {
		defer close(updates)
		stage, err := download(ctx, release, func(p ota.DownloadProgress) {
			select {
			case updates <- p:
			default:
			}
		})
		if ctx.Err() != nil {
			if stage != nil {
				_ = stage.Discard()
				stage = nil
			}
			err = ctx.Err()
		}
		return otaDownloadedMsg{id: id, stage: stage, err: err}
	}
	return work, waitOTAProgress(id, updates)
}

func (s *otaSession) cancelDownload() {
	if s.mutating() {
		return
	}
	if s.staged != nil {
		_ = s.staged.Discard()
		s.staged = nil
		s.setNotice(otaNoticeInfo, "Download discarded.")
	}
	if s.operation != otaDownloading {
		return
	}
	s.cancel()
	s.cancel = nil
	s.operation = otaIdle
	s.requestID++
	s.setNotice(otaNoticeInfo, "Download cancelled.")
}

func (s *otaSession) finishDownload(msg otaDownloadedMsg) bool {
	if s.operation != otaDownloading || msg.id != s.requestID {
		if msg.stage != nil {
			_ = msg.stage.Discard()
		}
		return false
	}
	s.cancel()
	s.cancel = nil
	s.operation = otaIdle
	if msg.err != nil {
		if msg.stage != nil {
			_ = msg.stage.Discard()
		}
		if errors.Is(msg.err, context.Canceled) {
			s.setNotice(otaNoticeInfo, "Download cancelled.")
		} else {
			s.setNotice(otaNoticeOperationFailed, "Download failed: "+msg.err.Error())
		}
		return true
	}
	if msg.stage == nil {
		s.setNotice(otaNoticeOperationFailed, "Download failed: missing verified file")
		return true
	}
	s.staged = msg.stage
	s.progress = ota.DownloadProgress{Stage: "verified", Received: msg.stage.Release.Size, Total: msg.stage.Release.Size}
	return true
}

type otaInstalledMsg struct {
	diskVersion string
	id          uint64
	result      ota.InstallResult
	err         error
}

func (s *otaSession) beginInstall() tea.Cmd {
	if s.busy() || s.staged == nil || s.restartRequired() {
		return nil
	}
	s.requestID++
	id := s.requestID
	stage := s.staged

	s.staged = nil
	s.operation = otaInstalling
	install := s.install
	parent := s.parent
	probe := s.probeDisk
	return func() tea.Msg {
		result, err := install(parent, stage)
		_ = stage.Discard()
		diskVersion := result.Version
		if err != nil {
			diskVersion = probeOTADisk(parent, probe)
		}
		return otaInstalledMsg{id: id, result: result, err: err, diskVersion: diskVersion}
	}
}

func (s *otaSession) finishInstall(msg otaInstalledMsg) bool {
	if s.operation != otaInstalling || msg.id != s.requestID {
		return false
	}
	s.operation = otaIdle
	s.diskVersion = msg.diskVersion
	s.diskUnknown = msg.diskVersion == ""
	if msg.err != nil {
		s.setNotice(otaNoticeOperationFailed, "Installation failed: "+msg.err.Error())
		return true
	}
	result := msg.result
	s.installed = &result
	s.diskVersion = result.Version
	s.diskUnknown = false
	s.setNotice(otaNoticeSuccess, "Update successful! Reopen luckfox-config.")
	return true
}

func (s *otaSession) busy() bool { return s.operation != otaIdle }
func (s *otaSession) mutating() bool {
	return s.operation == otaInstalling
}
func (s *otaSession) restartRequired() bool {
	return s.installed != nil || s.diskUnknown || (s.diskVersion != "" && s.diskVersion != s.current)
}

func probeOTADisk(ctx context.Context, probe func(context.Context) (string, error)) string {
	if probe == nil {
		return ""
	}
	version, err := probe(ctx)
	if err != nil {
		return ""
	}
	return version
}

func (s *otaSession) diskLabel() string {
	if s.diskUnknown {
		return "Unknown (inspection required)"
	}
	return s.diskVersion
}

func (s *otaSession) canUpdate() bool {
	return !s.busy() && !s.restartRequired() && s.result != nil && s.result.Status == ota.UpdateAvailable
}

func (s *otaSession) completeDownload(msg otaDownloadedMsg) tea.Cmd {
	if s.finishDownload(msg) && s.staged != nil {
		return s.beginInstall()
	}
	return nil
}

type otaMenu struct {
	session     *otaSession
	spinner     spinner.Model
	list        listCursor
	confirming  bool
	confirmList listCursor
	offset      int
	width       int
	height      int
}

func newOTAMenu(session *otaSession) *otaMenu {
	m := &otaMenu{session: session, spinner: newListSpinner(), width: 80, height: 24}
	m.list.setItems(m.listItems())
	if m.showUpdate() {
		m.list.moveTo(1)
	}
	return m
}

func (m *otaMenu) listItems() []listItem {
	s := m.session
	labels := []string{"Check for updates"}
	if m.showUpdate() {
		label := "Update to " + s.result.Release.Version
		if s.restartRequired() {
			label += " (reopen required)"
		}
		labels = append(labels, label)
	}
	items := make([]listItem, len(labels))
	for i, label := range labels {
		items[i] = listItem{Label: cleanOTAText(label)}
	}
	return items
}

func (m *otaMenu) Init() tea.Cmd {
	if m.session.busy() {
		return m.spinner.Tick
	}
	return nil
}

func (m *otaMenu) selectItem(index int) tea.Cmd {
	s := m.session
	m.offset = 0
	switch index {
	case 0:
		work := s.beginCheck()
		if work != nil {
			return tea.Batch(work, m.spinner.Tick)
		}
	case 1:
		if s.canUpdate() {
			m.confirming = true
			m.confirmList.setItems(m.confirmItems())
			m.confirmList.moveTo(0)
		}
	}
	return nil
}

func (m *otaMenu) confirmItems() []listItem {
	return []listItem{{Label: "No"}, {Label: "Yes"}}
}

func (m *otaMenu) back() tea.Cmd {
	m.session.cancelCheck()
	return func() tea.Msg { return otaBackMsg{} }
}

// The Update entry appears only after a check found a strictly newer release.
func (m *otaMenu) showUpdate() bool {
	s := m.session
	return s.result != nil && s.result.Status == ota.UpdateAvailable
}

func (m *otaMenu) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	s := m.session
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		if v.Width > 0 && v.Height > 0 {
			m.width = v.Width
			m.height = v.Height
			m.clampOffset()
		}
	case otaInstalledMsg:
		if s.finishInstall(v) {
			m.offset = 0
			m.list.moveTo(0)
		}
	case otaDownloadedMsg:
		m.offset = 0
		return m, s.completeDownload(v)
	case otaProgressMsg:
		if s.operation == otaDownloading && v.id == s.requestID {
			s.progress = v.progress
			return m, waitOTAProgress(v.id, v.updates)
		}
	case otaFinishedMsg:
		if s.finish(v) {
			m.offset = 0
			m.list.setItems(m.listItems())
			if m.showUpdate() {
				m.list.moveTo(1)
			} else {
				m.list.moveTo(0)
			}
		}
	case spinner.TickMsg:
		if s.busy() {
			var cmd tea.Cmd
			m.spinner, cmd = m.spinner.Update(v)
			return m, cmd
		}
	case tea.KeyMsg:
		if s.mutating() {
			return m, nil
		}
		if s.operation == otaDownloading {
			switch v.String() {
			case "esc", "q", "h":
				s.cancelDownload()
			}
			return m, nil
		}
		if m.confirming {
			m.confirmList.setItems(m.confirmItems())
			action, idx := m.confirmList.handleKey(v.String())
			switch action {
			case listKeyBack:
				m.confirming = false
				return m, nil
			case listKeySelect, listKeyPick:
				m.confirming = false
				if idx == 1 && s.canUpdate() {
					work, progress := s.beginDownload()
					return m, tea.Batch(work, progress, m.spinner.Tick)
				}
				return m, nil
			}
			return m, nil
		}
		switch v.String() {
		case "pgdown":
			m.offset += m.bodyHeight()
			m.clampOffset()
			return m, nil
		case "pgup":
			m.offset -= m.bodyHeight()
			m.clampOffset()
			return m, nil
		}
		m.list.setItems(m.listItems())
		action, idx := m.list.handleKey(v.String())
		switch action {
		case listKeyBack:
			return m, m.back()
		case listKeySelect, listKeyPick:
			return m, m.selectItem(idx)
		}
	}
	return m, nil
}

func cleanOTAText(text string) string {
	text = ansi.Strip(text)
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, text)
}

func (m *otaMenu) contextFields() []contextField {
	s := m.session
	fields := []contextField{{label: "Running", value: cleanOTAText(s.current)}}
	if disk := s.diskLabel(); disk != "" {
		fields = append(fields, contextField{label: "Installed on disk", value: cleanOTAText(disk)})
	}
	return fields
}

func (m *otaMenu) listRowCount() int {
	if m.showUpdate() {
		return 2
	}
	return 1
}

func (m *otaMenu) bodyHeight() int {
	// title, context fields, blank, list rows, blank, blank, help
	headerHeight := 1 + len(m.contextFields()) + 1 + m.listRowCount() + 1 + 1 + 1
	return max(1, m.height-headerHeight)
}
func (m *otaMenu) bodyLines() []string {
	return strings.Split(ansi.Hardwrap(cleanOTAText(m.body()), max(1, m.width), true), "\n")
}

func (m *otaMenu) body() string {
	var parts []string
	// While checking, the notice is rendered as the shared loading line in View.
	if m.session.operation != otaChecking && m.session.notice != "" {
		switch m.session.noticeKind {
		case otaNoticeCheckFailed, otaNoticeOperationFailed:
			parts = append(parts, renderError(m.session.notice))
		case otaNoticeSuccess:
			parts = append(parts, renderSuccess(m.session.notice))
		default:
			parts = append(parts, m.session.notice)
		}
	}
	if result := m.session.result; result != nil {
		detail := "Latest: " + result.Release.Version
		if len(result.Failures) > 0 {
			detail += fmt.Sprintf("\nRecovered source failures: %d", len(result.Failures))
		}
		if notes := result.Release.ChangeLog["en"]; notes != "" {
			detail += "\n\nRelease notes:\n" + notes
		}
		parts = append(parts, detail)
	}
	return strings.Join(parts, "\n\n")
}

func (m *otaMenu) clampOffset() {
	m.offset = max(0, min(m.offset, max(0, len(m.bodyLines())-m.bodyHeight())))
}

func (m *otaMenu) viewConfirm() string {
	s := m.session
	var context []contextField
	if s.result != nil {
		context = append(context, contextField{
			label: "Update luckfox-config?",
			value: cleanOTAText(s.current) + " -> " + cleanOTAText(s.result.Release.Version),
		})
	}
	m.confirmList.setItems(m.confirmItems())
	return screen{
		title:   "Confirm Update",
		context: context,
		body:    m.confirmList.renderRows(),
		help:    helpLine(helpKeys),
	}.render()
}

func (m *otaMenu) View() string {
	s := m.session

	if m.confirming {
		return m.viewConfirm()
	}
	if s.operation == otaDownloading || s.operation == otaInstalling {
		return m.viewProgress()
	}

	message := ""
	if s.operation == otaChecking {
		message = spinnerLine(m.spinner.View(), s.notice)
	} else {
		lines := m.bodyLines()
		offset := max(0, min(m.offset, max(0, len(lines)-m.bodyHeight())))
		end := min(len(lines), offset+m.bodyHeight())
		message = strings.Join(lines[offset:end], "\n")
	}

	m.list.setItems(m.listItems())
	return screen{
		title:   "Update",
		context: m.contextFields(),
		body:    m.list.renderRows(),
		message: message,
		help:    helpLine(helpKeys),
	}.render()
}

func (m *otaMenu) viewProgress() string {
	var body strings.Builder
	s := m.session

	if s.operation == otaDownloading {
		p := s.progress
		stage := p.Stage
		if stage == "" {
			stage = "downloading"
		}
		msg := fmt.Sprintf("%s %d / %d bytes", stage, p.Received, p.Total)
		if p.Elapsed > 0 {
			msg += fmt.Sprintf(" (%.1f KiB/s)", float64(p.Received)/1024/p.Elapsed.Seconds())
		}
		body.WriteString(progressBlock(m.spinner.View(), p.Received, p.Total, msg))
	} else {
		body.WriteString(spinnerLine(m.spinner.View(), "Installing...") + "\n")
	}

	return screen{
		title: "Update",
		body:  body.String(),
		help:  helpLine(helpKeys),
	}.render()
}
