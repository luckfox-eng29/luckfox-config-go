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

// progressBarWidth is the shared width for ASCII progress bars.
const progressBarWidth = 24

// foldLoadingText flattens multi-line loading messages into a single line.
func foldLoadingText(message string) string {
	return asciiFold(strings.ReplaceAll(message, "\n", " | "))
}

func spinnerLine(view, message string) string {
	return view + " " + successStyle.Render(foldLoadingText(message))
}

// progressPercent returns a clamped 0-100 percentage.
func progressPercent(received, total int64) int64 {
	if total <= 0 {
		return 0
	}
	return min(int64(100), max(int64(0), received*100/total))
}

func progressBar(received, total int64, width int) string {
	filled := 0
	if total > 0 {
		filled = int(received * int64(width) / total)
	}
	filled = max(0, min(width, filled))
	return "[" + strings.Repeat("#", filled) + strings.Repeat("-", width-filled) + "]"
}

// progressBlock renders the shared progress layout: a bar line with padded
// percentage and message, followed by the green waiting spinner line.
func progressBlock(view string, received, total int64, message string) string {
	return fmt.Sprintf("%s %3d%% %s\n\n%s\n",
		progressBar(received, total, progressBarWidth),
		progressPercent(received, total),
		foldLoadingText(message),
		spinnerLine(view, "Please wait..."))
}
