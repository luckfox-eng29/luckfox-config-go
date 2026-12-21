/*
 * SPDX-FileCopyrightText: 2026 Luckfox Team
 *
 * SPDX-License-Identifier: Apache-2.0
 */

package tui

import (
	"fmt"
	"strings"
)

// contextField is a dim label with a normal value shown below the title and
// above the screen body.
type contextField struct {
	label string
	value string
}

// screen describes a TUI page using the shared layout:
//
//	<title>
//	<context fields>
//	<blank>
//	<body>
//	<blank>
//	<message> (optional)
//	<blank>
//	<help>
type screen struct {
	title   string
	context []contextField
	body    string
	message string
	help    string
}

func (s screen) render() string {
	var b strings.Builder
	b.WriteString(renderTitle(s.title))
	b.WriteByte('\n')
	for _, field := range s.context {
		fmt.Fprintf(&b, "%s %s\n", dimStyle.Render(field.label+":"), normalStyle.Render(field.value))
	}
	if s.body != "" {
		b.WriteByte('\n')
		b.WriteString(strings.TrimRight(s.body, "\n"))
		b.WriteByte('\n')
	}
	if s.message != "" {
		b.WriteByte('\n')
		b.WriteString(strings.TrimRight(s.message, "\n"))
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	b.WriteString(s.help)
	return b.String()
}
