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
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type DownloadProgress struct {
	Stage     string
	SourceURL string
	Received  int64
	Total     int64
	Elapsed   time.Duration
	Budget    time.Duration
}

// StagedRelease holds a verified temporary download owned by the caller.
type StagedRelease struct {
	Path      string
	Release   Manifest
	SourceURL string
	Failures  []SourceFailure
}

func (s *StagedRelease) Discard() error {
	if s == nil || s.Path == "" {
		return nil
	}
	err := os.Remove(s.Path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// The progress callback must return promptly.
func (u *Updater) Download(ctx context.Context, m Manifest, progress func(DownloadProgress)) (*StagedRelease, error) {
	platform, err := CurrentPlatform()
	if err != nil {
		return nil, err
	}
	return u.downloadFor(ctx, m, platform, progress)
}

func (u *Updater) downloadFor(ctx context.Context, m Manifest, platform Platform, progress func(DownloadProgress)) (*StagedRelease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := m.Validate(platform); err != nil {
		return nil, err
	}
	paths, err := u.config.Paths()
	if err != nil {
		return nil, err
	}
	defer u.client.http.CloseIdleConnections()
	file, err := os.CreateTemp(filepath.Dir(paths.Target), ".luckfox-config-ota-*")
	if err != nil {
		return nil, fmt.Errorf("create download staging file: %w", err)
	}
	path := file.Name()
	if err = file.Close(); err != nil {
		os.Remove(path)
		return nil, err
	}
	retained := false
	defer func() {
		if !retained {
			_ = os.Remove(path)
		}
	}()
	report := func(p DownloadProgress) {
		if progress != nil {
			progress(p)
		}
	}
	address, failures, err := u.downloadPayload(ctx, path, m, report)
	if err != nil {
		return nil, err
	}
	validationCtx, cancel := context.WithTimeoutCause(ctx, u.timing.validation, fmt.Errorf("local validation exceeded %s: %w", u.timing.validation, context.DeadlineExceeded))
	defer cancel()
	report(DownloadProgress{Stage: "validating", SourceURL: address, Received: m.Size, Total: m.Size})
	if err = prepareStagedFile(validationCtx, path); err == nil {
		err = u.validateStage(validationCtx, path, m, platform)
	}
	if validationCtx.Err() != nil {
		return nil, context.Cause(validationCtx)
	}
	if err != nil {
		return nil, fmt.Errorf("validate downloaded program: %w", err)
	}
	retained = true
	return &StagedRelease{Path: path, Release: m, SourceURL: address, Failures: failures}, nil
}

func (u *Updater) downloadPayload(ctx context.Context, path string, m Manifest, report func(DownloadProgress)) (string, []SourceFailure, error) {
	sources := append([]string{m.DownloadURL}, m.FallbackURLs...)
	perSource, total := u.timing.downloadBudgets(m.Size, len(sources))
	ctx, cancel := context.WithTimeoutCause(ctx, total, fmt.Errorf("download exceeded total budget %s: %w", total, context.DeadlineExceeded))
	defer cancel()
	var failures []SourceFailure
	for _, address := range sources {
		if ctx.Err() != nil {
			return "", failures, context.Cause(ctx)
		}
		sourceCtx, sourceCancel := context.WithTimeoutCause(ctx, perSource, fmt.Errorf("download source exceeded %s: %w", perSource, context.DeadlineExceeded))
		reportSource := func(p DownloadProgress) { p.Budget = perSource; report(p) }
		reportSource(DownloadProgress{Stage: "downloading", SourceURL: address, Total: m.Size})
		err := u.downloadOne(sourceCtx, address, path, m, reportSource)
		if sourceCtx.Err() != nil {
			err = errors.Join(err, context.Cause(sourceCtx))
		}
		sourceCancel()
		if ctx.Err() != nil {
			return "", failures, context.Cause(ctx)
		}
		if err == nil {
			return address, failures, nil
		}
		var local *stagingError
		if errors.As(err, &local) {
			return "", failures, err
		}
		failures = append(failures, SourceFailure{URL: address, Attempt: 1, Err: err})
	}
	causes := make([]error, 0, len(failures))
	for _, f := range failures {
		causes = append(causes, f)
	}
	return "", failures, fmt.Errorf("all binary sources failed: %w", errors.Join(causes...))
}

func prepareStagedFile(ctx context.Context, path string) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	if err = file.Chmod(0755); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	return file.Close()
}

type stagingError struct{ err error }

func (e *stagingError) Error() string { return "write download staging file: " + e.err.Error() }
func (e *stagingError) Unwrap() error { return e.err }

func (u *Updater) downloadOne(ctx context.Context, address, path string, m Manifest, report func(DownloadProgress)) error {
	started := time.Now()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if err := ValidateHTTPSURL(address); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "luckfox-config-ota")
	resp, err := u.client.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			err = context.Cause(ctx)
		}
		return fmt.Errorf("download: %w", err)
	}
	defer resp.Body.Close()
	idle := time.AfterFunc(u.timing.downloadIdle, func() {
		cancel(fmt.Errorf("no data received for %s: %w", u.timing.downloadIdle, context.DeadlineExceeded))
	})
	idle.Stop()
	defer idle.Stop()
	if resp.StatusCode != http.StatusOK {
		return responseError(resp)
	}
	if resp.ContentLength >= 0 && resp.ContentLength != m.Size {
		return fmt.Errorf("download size header %d does not match %d", resp.ContentLength, m.Size)
	}
	if resp.Header.Get("Content-Encoding") != "" && resp.Header.Get("Content-Encoding") != "identity" {
		return errors.New("unexpected binary content encoding")
	}

	out, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return &stagingError{err: err}
	}
	defer out.Close()
	if err = out.Chmod(0600); err != nil {
		return &stagingError{err: err}
	}
	hash := sha256.New()
	writer := &progressWriter{writer: io.MultiWriter(out, hash), total: m.Size, source: address, report: report, started: started}
	n, err := io.Copy(writer, io.LimitReader(&downloadActivityReader{reader: resp.Body, idle: idle, timeout: u.timing.downloadIdle}, m.Size+1))
	if err != nil {
		if ctx.Err() != nil {
			err = context.Cause(ctx)
		}
		return fmt.Errorf("read binary after %s (%d/%d bytes): %w", time.Since(started).Round(time.Millisecond), n, m.Size, err)
	}
	if n != m.Size {
		return fmt.Errorf("download size %d does not match %d: %w", n, m.Size, io.ErrUnexpectedEOF)
	}
	if !strings.EqualFold(hex.EncodeToString(hash.Sum(nil)), m.SHA256) {
		return errors.New("binary SHA256 mismatch")
	}
	if err = out.Close(); err != nil {
		return &stagingError{err: err}
	}
	return nil
}

type downloadActivityReader struct {
	reader  io.Reader
	idle    *time.Timer
	timeout time.Duration
}

func (r *downloadActivityReader) Read(b []byte) (int, error) {
	r.idle.Reset(r.timeout)
	n, err := r.reader.Read(b)
	r.idle.Stop()
	return n, err
}

type progressWriter struct {
	writer          io.Writer
	total, received int64
	source          string
	last            time.Time
	started         time.Time
	report          func(DownloadProgress)
}

func (w *progressWriter) Write(b []byte) (int, error) {
	n, err := w.writer.Write(b)
	if err != nil {
		err = &stagingError{err: err}
	}
	w.received += int64(n)
	if time.Since(w.last) >= 100*time.Millisecond || w.received >= w.total {
		w.last = time.Now()
		w.report(DownloadProgress{Stage: "downloading", SourceURL: w.source, Received: w.received, Total: w.total, Elapsed: time.Since(w.started)})
	}
	return n, err
}

func validateStagedBinary(ctx context.Context, path string, m Manifest, platform Platform) error {
	if _, err := InspectBinary(path, platform); err != nil {
		return err
	}
	got, err := readProgramVersion(ctx, path)
	if err != nil {
		return err
	}
	if got != m.Version {
		return errors.New("downloaded program reports an unexpected version")
	}
	return nil
}

func readProgramVersion(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, defaultTiming.probe, fmt.Errorf("program version probe exceeded %s: %w", defaultTiming.probe, context.DeadlineExceeded))
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.WaitDelay = defaultTiming.probeWait
	output := &limitedOutput{}
	cmd.Stdout = output
	cmd.Stderr = output
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	if err != nil {
		return "", fmt.Errorf("version probe failed: %w", err)
	}
	fields := strings.Fields(output.text.String())
	if output.overflow || len(fields) == 0 {
		return "", errors.New("program reports an invalid version")
	}
	if err := ValidateReleaseVersion(fields[0]); err != nil {
		return "", err
	}
	return fields[0], nil
}

type limitedOutput struct {
	text     strings.Builder
	overflow bool
}

func (w *limitedOutput) Write(b []byte) (int, error) {
	n := len(b)
	remaining := 4096 - w.text.Len()
	if len(b) > remaining {
		w.overflow = true
		b = b[:max(0, remaining)]
	}
	_, _ = w.text.Write(b)
	return n, nil
}
