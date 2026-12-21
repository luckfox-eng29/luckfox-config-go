/*
 * SPDX-FileCopyrightText: 2026 Luckfox Team
 *
 * SPDX-License-Identifier: Apache-2.0
 */

package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

var (
	titleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("12")).
			MarginBottom(1)

	selectedStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("10")).
			Bold(true)

	normalStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("7"))

	errorStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("9")).
			Bold(true)

	successStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("10"))

	dimStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("8"))

	helpStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("8")).
			MarginTop(1)
)

var helpKeys = asciiHelp("↑/↓/j/k navigate • 1-9/a-z select • enter select • esc/h back • q quit")

func renderTitle(text string) string {
	return titleStyle.Render("=== " + asciiFold(text) + " ===")
}

func renderSuccess(text string) string {
	return successStyle.Render("[+] " + asciiFold(text))
}

func renderError(text string) string {
	return errorStyle.Render("[x] " + asciiFold(text))
}

func helpLine(text string) string {
	return helpStyle.Render(asciiHelp(asciiFold(text)))
}

func asciiFold(s string) string {
	return strings.NewReplacer(
		"—", "-",
		"°", " deg",
		"–", "-",
	).Replace(s)
}
