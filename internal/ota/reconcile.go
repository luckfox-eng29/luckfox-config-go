/*
 * SPDX-FileCopyrightText: 2026 Luckfox Team
 *
 * SPDX-License-Identifier: Apache-2.0
 */

package ota

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const stagingStaleAge = time.Hour

// Reconcile cleans up leftovers from previous OTA runs and recovers interrupted
// installations. It returns a user-facing notice when manual attention is needed.
func (c Config) Reconcile() (string, error) {
	paths, err := c.Paths()
	if err != nil {
		return "", err
	}
	unlock, err := lockInstallation(paths.Lock)
	if err != nil {
		return "", err
	}
	defer func() {
		unlock()
		_ = os.Remove(paths.Lock)
	}()
	dir := filepath.Dir(paths.Target)
	state, err := c.ReadInstallState()
	if err != nil {
		return "", fmt.Errorf("read installation record: %w", err)
	}
	if state == nil {
		removeStaleTemps(dir, false)
		return "", nil
	}
	switch state.Phase {
	case "installed", "failed", "restored":
		removeStaleTemps(dir, true)
		_ = os.Remove(paths.Backup)
		if err = os.Remove(paths.State); err != nil && !os.IsNotExist(err) {
			return "", fmt.Errorf("remove installation record: %w", err)
		}
		return "", nil
	case "installing":
		current, err := hashInstallFile(context.Background(), paths.Target)
		if err != nil {
			return "Interrupted OTA operation detected.", nil
		}
		switch {
		case strings.EqualFold(current, state.SHA256):
			removeStaleTemps(dir, true)
			_ = os.Remove(paths.Backup)
			if err = os.Remove(paths.State); err != nil && !os.IsNotExist(err) {
				return "", fmt.Errorf("remove installation record: %w", err)
			}
			return "Recovered completed OTA update.", nil
		case strings.EqualFold(current, state.PreviousSHA256):
			removeStaleTemps(dir, true)
			_ = os.Remove(paths.Backup)
			if err = os.Remove(paths.State); err != nil && !os.IsNotExist(err) {
				return "", fmt.Errorf("remove installation record: %w", err)
			}
			return "Cleaned interrupted OTA update.", nil
		default:
			return "Interrupted OTA operation detected.", nil
		}
	default:
		return "", errors.New("invalid OTA installation phase")
	}
}

func removeStaleTemps(dir string, includeStaging bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	now := time.Now()
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		staging := strings.HasPrefix(name, ".luckfox-config-ota-")
		if !staging && !strings.HasPrefix(name, ".luckfox-config-backup-") && !strings.HasPrefix(name, ".luckfox-config-state-") {
			continue
		}
		if staging && !includeStaging {
			info, err := entry.Info()
			if err != nil || now.Sub(info.ModTime()) < stagingStaleAge {
				continue
			}
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
}
