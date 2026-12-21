/*
 * SPDX-FileCopyrightText: 2026 Luckfox Team
 *
 * SPDX-License-Identifier: Apache-2.0
 */

package ota

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"luckfox-config/internal/version"
)

type InstallResult struct {
	Version string
	Target  string
	Backup  string
}

type InstallState struct {
	Phase          string `json:"phase"`
	Version        string `json:"version"`
	PreviousSHA256 string `json:"previous_sha256"`
	SHA256         string `json:"sha256"`
	UpdatedAt      string `json:"updated_at"`
}

// ReadInstallState reads the local installation record, or returns nil when absent.
func (c Config) ReadInstallState() (*InstallState, error) {
	paths, err := c.Paths()
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(paths.State, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("OTA installation record must be a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, 16385))
	if err != nil {
		return nil, err
	}
	if len(b) > 16384 {
		return nil, errors.New("OTA installation record too large")
	}
	var state InstallState
	if err = json.Unmarshal(b, &state); err != nil {
		return nil, err
	}
	switch state.Phase {
	case "installing", "installed", "failed", "restored":
	default:
		return nil, errors.New("invalid OTA installation phase")
	}
	return &state, nil
}

// Cancellation is honored until replacement; configuration is not applied.
func (u *Updater) Install(ctx context.Context, stage *StagedRelease) (InstallResult, error) {
	platform, err := CurrentPlatform()
	if err != nil {
		return InstallResult{}, err
	}
	return u.installFor(ctx, stage, platform, version.Version, os.Rename, syncInstallDir)
}

func (u *Updater) installFor(ctx context.Context, stage *StagedRelease, platform Platform, current string, rename func(string, string) error, syncDir func(string) error) (InstallResult, error) {
	var result InstallResult
	if stage == nil {
		return result, errors.New("no verified download")
	}
	if err := stage.Release.Validate(platform); err != nil {
		return result, err
	}
	newer, err := stage.Release.IsNewerThan(current)
	if err != nil {
		return result, err
	}
	if !newer {
		return result, errors.New("release must be newer than the running version")
	}
	paths, err := u.config.Paths()
	if err != nil {
		return result, err
	}
	dir := filepath.Dir(paths.Target)
	if filepath.Clean(filepath.Dir(stage.Path)) != dir || !strings.HasPrefix(filepath.Base(stage.Path), ".luckfox-config-ota-") {
		return result, errors.New("staging file must be an OTA temporary file beside the install target")
	}
	unlock, err := lockInstallation(paths.Lock)
	if err != nil {
		return result, err
	}
	installed := false
	defer func() {
		unlock()
		if installed {
			_ = os.Remove(paths.Lock)
		}
	}()
	state, err := u.config.ReadInstallState()
	if err != nil {
		return result, fmt.Errorf("read installation state: %w", err)
	}
	if state != nil && state.Phase == "installing" {
		return result, fmt.Errorf("unfinished installation; inspect %s and backup %s before retrying", paths.State, paths.Backup)
	}
	targetInfo, err := regularInstallFile(paths.Target)
	if err != nil {
		return result, err
	}
	stageInfo, err := regularInstallFile(stage.Path)
	if err != nil {
		return result, err
	}
	if os.SameFile(targetInfo, stageInfo) {
		return result, errors.New("download and installed file must be different files")
	}
	if err = checkMetadataSpace(dir); err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, defaultTiming.install)
	defer cancel()
	previousHash, err := u.validateInstallPayload(ctx, stage, paths.Target, platform)
	if err != nil {
		return result, err
	}

	if err = sameInstallFile(paths.Target, targetInfo); err != nil {
		return result, err
	}
	if err = sameInstallFile(stage.Path, stageInfo); err != nil {
		return result, err
	}
	if err = ctx.Err(); err != nil {
		return result, err
	}
	if err = publishInstallBackup(paths, rename, syncDir); err != nil {
		return result, err
	}
	record := InstallState{Phase: "installing", Version: stage.Release.Version, PreviousSHA256: previousHash, SHA256: strings.ToLower(stage.Release.SHA256)}
	if err = writeInstallState(paths.State, record); err != nil {
		return result, fmt.Errorf("record installation before replacement: %w", err)
	}
	if err = ctx.Err(); err != nil {
		return result, recordInstallFailure(paths.State, record, err)
	}
	if err = sameInstallFile(paths.Target, targetInfo); err != nil {
		return result, recordInstallFailure(paths.State, record, err)
	}
	if err = rename(stage.Path, paths.Target); err != nil {
		return result, recordInstallFailure(paths.State, record, fmt.Errorf("replace program (old version retained): %w", err))
	}

	if err = finalizeInstall(paths, record, rename, syncDir); err != nil {
		return result, err
	}
	result = InstallResult{Version: stage.Release.Version, Target: paths.Target}
	if err = os.Remove(paths.Backup); err != nil && !os.IsNotExist(err) {
		result.Backup = paths.Backup
	}
	installed = true
	return result, nil
}

func regularInstallFile(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return nil, fmt.Errorf("%s must be a nonempty regular file, not a symlink", path)
	}
	return info, nil
}

func sameInstallFile(path string, expected os.FileInfo) error {
	info, err := regularInstallFile(path)
	if err != nil {
		return err
	}
	if !os.SameFile(info, expected) {
		return fmt.Errorf("file changed during installation: %s", path)
	}
	return nil
}

func verifyStagedBytes(ctx context.Context, stage *StagedRelease) error {
	info, err := regularInstallFile(stage.Path)
	if err != nil {
		return err
	}
	if info.Size() != stage.Release.Size {
		return errors.New("staged binary size changed")
	}
	hash, err := hashInstallFile(ctx, stage.Path)
	if err != nil {
		return err
	}
	if !strings.EqualFold(hash, stage.Release.SHA256) {
		return errors.New("staged binary SHA256 changed")
	}
	f, err := os.OpenFile(stage.Path, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = f.Chmod(0755); err != nil {
		return err
	}
	return f.Sync()
}

func hashInstallFile(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	hash := sha256.New()
	buffer := make([]byte, 32<<10)
	for {
		if err = ctx.Err(); err != nil {
			return "", err
		}
		n, readErr := f.Read(buffer)
		if n > 0 {
			_, _ = hash.Write(buffer[:n])
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return "", readErr
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func linkInstallFile(source, dir string) (string, error) {
	f, err := os.CreateTemp(dir, ".luckfox-config-backup-*")
	if err != nil {
		return "", err
	}
	name := f.Name()
	if err = f.Close(); err != nil {
		os.Remove(name)
		return "", err
	}
	if err = os.Remove(name); err != nil {
		return "", err
	}
	if err = os.Link(source, name); err != nil {
		return "", err
	}
	return name, nil
}

func syncInstallDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func writeInstallState(path string, state InstallState) error {
	state.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	b, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".luckfox-config-state-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncInstallDir(filepath.Dir(path))
}

func lockInstallation(path string) (func(), error) {
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, fmt.Errorf("open installation lock: %w", err)
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, errors.New("another installation is running")
	}
	return func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); _ = lock.Close() }, nil
}

func checkMetadataSpace(dir string) error {
	var space syscall.Statfs_t
	if err := syscall.Statfs(dir, &space); err != nil {
		return err
	}
	if space.Bavail*uint64(space.Bsize) < 64<<10 {
		return errors.New("insufficient space for OTA metadata")
	}
	return nil
}

func (u *Updater) validateInstallPayload(ctx context.Context, stage *StagedRelease, target string, platform Platform) (string, error) {
	if err := verifyStagedBytes(ctx, stage); err != nil {
		return "", err
	}
	if err := u.validateStage(ctx, stage.Path, stage.Release, platform); err != nil {
		return "", err
	}
	installedVersion, err := u.installedVersion(ctx, target)
	if err != nil {
		return "", fmt.Errorf("read installed program version: %w", err)
	}
	newer, err := stage.Release.IsNewerThan(installedVersion)
	if err != nil {
		return "", err
	}
	if !newer {
		return "", fmt.Errorf("release must be newer than installed target %s", installedVersion)
	}

	return hashInstallFile(ctx, target)
}

func publishInstallBackup(paths Paths, rename func(string, string) error, syncDir func(string) error) error {
	dir := filepath.Dir(paths.Target)
	backupTemp, err := linkInstallFile(paths.Target, dir)
	if err != nil {
		return fmt.Errorf("backup old program: %w", err)
	}
	defer os.Remove(backupTemp)
	if err = rename(backupTemp, paths.Backup); err != nil {
		return fmt.Errorf("publish backup: %w", err)
	}
	if err = syncDir(dir); err != nil {
		return fmt.Errorf("sync backup: %w", err)
	}
	return nil
}

func finalizeInstall(paths Paths, record InstallState, rename func(string, string) error, syncDir func(string) error) error {
	commitErr := commitInstallState(paths, record, "installed", syncDir)
	if commitErr == nil {
		return nil
	}
	if restoreErr := restoreInstallBackup(paths.Backup, paths.Target, rename); restoreErr != nil {
		return fmt.Errorf("installation failed: %v; automatic restoration failed: %w; backup retained at %s", commitErr, restoreErr, paths.Backup)
	}
	record.Phase = "restored"
	return errors.Join(fmt.Errorf("installation failed; previous program restored: %w", commitErr), writeInstallState(paths.State, record))
}

func commitInstallState(paths Paths, record InstallState, phase string, syncDir func(string) error) error {
	if err := syncDir(filepath.Dir(paths.Target)); err != nil {
		return err
	}
	record.Phase = phase
	return writeInstallState(paths.State, record)
}

func recordInstallFailure(path string, record InstallState, cause error) error {
	record.Phase = "failed"
	return errors.Join(cause, writeInstallState(path, record))
}

func restoreInstallBackup(source, target string, rename func(string, string) error) error {
	temp, err := linkInstallFile(source, filepath.Dir(target))
	if err != nil {
		return err
	}
	defer os.Remove(temp)
	if err = rename(temp, target); err != nil {
		return err
	}
	return syncInstallDir(filepath.Dir(target))
}
