/*
 * SPDX-FileCopyrightText: 2026 Luckfox Team
 *
 * SPDX-License-Identifier: Apache-2.0
 */

package ota

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"sort"
	"strconv"
	"time"

	"luckfox-config/internal/version"
)

type CheckStatus string

const (
	UpdateAvailable CheckStatus = "update_available"
	UpToDate        CheckStatus = "up_to_date"
	LocalNewer      CheckStatus = "local_newer"
)

type CheckResult struct {
	Status         CheckStatus
	CurrentVersion string
	Platform       Platform
	Release        Manifest
	SourceURL      string
	Failures       []SourceFailure
}

type checkPolicy struct {
	request  time.Duration
	total    time.Duration
	attempts int
}

type timingPolicy struct {
	check                                                    checkPolicy
	connect, tls, headers, idleConnection                    time.Duration
	retryDelay, retryJitter                                  time.Duration
	downloadIdle, downloadMin, downloadMax, downloadTotalMax time.Duration
	downloadMargin                                           time.Duration
	minimumBytesPerSecond                                    int64
	validation, probe, probeWait, install                    time.Duration
}

var defaultTiming = timingPolicy{
	check:   checkPolicy{request: 6 * time.Second, total: 30 * time.Second, attempts: 2},
	connect: 3 * time.Second, tls: 3 * time.Second, headers: 4 * time.Second,
	idleConnection: 30 * time.Second,
	retryDelay:     500 * time.Millisecond, retryJitter: 250 * time.Millisecond,
	downloadIdle: 30 * time.Second,
	downloadMin:  3 * time.Minute, downloadMax: 20 * time.Minute,
	downloadTotalMax: 30 * time.Minute, downloadMargin: time.Minute,
	minimumBytesPerSecond: 20 * 1024,
	validation:            20 * time.Second, probe: 5 * time.Second, probeWait: time.Second, install: 20 * time.Second,
}

func (p timingPolicy) downloadBudgets(size int64, sources int) (time.Duration, time.Duration) {
	seconds := (size + p.minimumBytesPerSecond - 1) / p.minimumBytesPerSecond
	perSource := min(p.downloadMax, max(p.downloadMin, time.Duration(seconds)*time.Second+p.downloadMargin))
	return perSource, min(p.downloadTotalMax, perSource*time.Duration(sources))
}

type Updater struct {
	installedVersion func(context.Context, string) (string, error)
	timing           timingPolicy
	validateStage    func(context.Context, string, Manifest, Platform) error
	config           Config
	client           *manifestClient
}

func NewUpdater(config Config) *Updater {
	snapshot := config
	snapshot.Channels = make(map[Platform]Channel, len(config.Channels))
	for platform, channel := range config.Channels {
		snapshot.Channels[platform] = Channel{ManifestURLs: append([]string(nil), channel.ManifestURLs...)}
	}
	return &Updater{
		config:           snapshot,
		client:           newManifestClient(),
		timing:           defaultTiming,
		validateStage:    validateStagedBinary,
		installedVersion: readProgramVersion,
	}
}

func (u *Updater) Check(ctx context.Context) (CheckResult, error) {
	platform, err := CurrentPlatform()
	if err != nil {
		return CheckResult{}, err
	}
	return u.checkFor(ctx, version.Version, platform, u.timing.check)
}

func (u *Updater) checkFor(ctx context.Context, current string, platform Platform, policy checkPolicy) (CheckResult, error) {
	result := CheckResult{CurrentVersion: current, Platform: platform}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if current == "dev" {
		return result, ErrUnknownCurrentVersion
	}
	if err := ValidateReleaseVersion(current); err != nil {
		return result, err
	}
	channel, err := u.config.ChannelFor(platform)
	if err != nil {
		return result, err
	}
	manifest, source, failures, err := u.client.fetch(ctx, channel, platform, policy)
	result.Failures = failures
	if err != nil {
		return result, err
	}
	order, err := CompareVersions(manifest.Version, current)
	if err != nil {
		return result, err
	}
	result.Release = manifest
	result.SourceURL = source
	switch {
	case order > 0:
		result.Status = UpdateAvailable
	case order < 0:
		result.Status = LocalNewer
	default:
		result.Status = UpToDate
	}
	return result, nil
}

type manifestClient struct {
	http   *http.Client
	timing timingPolicy
}

func newManifestClient() *manifestClient {
	p := defaultTiming
	return &manifestClient{
		http: &http.Client{
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				DialContext:           (&net.Dialer{Timeout: p.connect, KeepAlive: p.idleConnection}).DialContext,
				TLSHandshakeTimeout:   p.tls,
				ResponseHeaderTimeout: p.headers,
				IdleConnTimeout:       p.idleConnection,
			},
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return errors.New("too many OTA redirects")
				}
				return ValidateHTTPSURL(req.URL.String())
			},
		},
		timing: p,
	}
}

type SourceFailure struct {
	URL     string
	Attempt int
	Err     error
}

func (f SourceFailure) Error() string {
	return fmt.Sprintf("%s (attempt %d): %v", f.URL, f.Attempt, f.Err)
}

func (f SourceFailure) Unwrap() error { return f.Err }

func (c *manifestClient) fetch(ctx context.Context, channel Channel, platform Platform, policy checkPolicy) (Manifest, string, []SourceFailure, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, policy.total, fmt.Errorf("update check exceeded %s: %w", policy.total, context.DeadlineExceeded))
	defer cancel()
	defer c.http.CloseIdleConnections()
	type pendingSource struct {
		address string
		ready   time.Time
	}
	pending := make([]pendingSource, 0, len(channel.ManifestURLs))
	for _, address := range channel.ManifestURLs {
		pending = append(pending, pendingSource{address: address})
	}
	var failures []SourceFailure
	for attempt := 1; attempt <= policy.attempts && len(pending) > 0; attempt++ {
		sort.SliceStable(pending, func(i, j int) bool { return pending[i].ready.Before(pending[j].ready) })
		var next []pendingSource
		for _, source := range pending {
			if err := ctx.Err(); err != nil {
				return Manifest{}, "", failures, context.Cause(ctx)
			}
			if delay := time.Until(source.ready); delay > 0 {
				if deadline, ok := ctx.Deadline(); ok && !source.ready.Before(deadline) {
					continue
				}
				if err := waitRetry(ctx, delay); err != nil {
					return Manifest{}, "", failures, context.Cause(ctx)
				}
			}
			manifest, retry, err := c.fetchOne(ctx, source.address, platform, policy.request)
			if err == nil {
				return manifest, source.address, failures, nil
			}
			failures = append(failures, SourceFailure{URL: source.address, Attempt: attempt, Err: err})
			if ctx.Err() != nil {
				return Manifest{}, "", failures, context.Cause(ctx)
			}
			if retry && attempt < policy.attempts {
				delay := c.timing.retryDelay
				if c.timing.retryJitter > 0 {
					delay += time.Duration(rand.Int64N(int64(c.timing.retryJitter)))
				}
				var status *httpStatusError
				if errors.As(err, &status) {
					delay = max(delay, status.retryAfter)
				}
				next = append(next, pendingSource{address: source.address, ready: time.Now().Add(delay)})
			}
		}
		pending = next
	}
	errs := make([]error, 0, len(failures))
	for _, failure := range failures {
		errs = append(errs, failure)
	}
	return Manifest{}, "", failures, fmt.Errorf("all update sources failed: %w", errors.Join(errs...))
}

func waitRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c *manifestClient) fetchOne(ctx context.Context, address string, platform Platform, timeout time.Duration) (Manifest, bool, error) {
	if err := ValidateHTTPSURL(address); err != nil {
		return Manifest{}, false, err
	}
	ctx, cancel := context.WithTimeoutCause(ctx, timeout, fmt.Errorf("manifest request exceeded %s: %w", timeout, context.DeadlineExceeded))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return Manifest{}, false, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("Pragma", "no-cache")
	req.Header.Set("User-Agent", "luckfox-config-ota")
	resp, err := c.http.Do(req)
	if err != nil {
		return Manifest{}, retryableRequest(err), fmt.Errorf("request manifest: %w", errors.Join(err, context.Cause(ctx)))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		status := responseError(resp)
		return Manifest{}, status.retryable(), status
	}
	if resp.ContentLength > MaxManifestSize {
		return Manifest{}, false, fmt.Errorf("manifest exceeds %d bytes", MaxManifestSize)
	}
	manifest, err := ParseManifest(resp.Body, platform)
	if err != nil {
		return Manifest{}, retryableRequest(err), errors.Join(err, context.Cause(ctx))
	}
	if err := manifest.ResolveURLs(address); err != nil {
		return Manifest{}, false, errors.Join(err, context.Cause(ctx))
	}
	if err := manifest.Validate(platform); err != nil {
		return Manifest{}, false, errors.Join(err, context.Cause(ctx))
	}
	return manifest, false, nil
}

func (u *Updater) InstalledVersion(ctx context.Context) (string, error) {
	paths, err := u.config.Paths()
	if err != nil {
		return "", err
	}
	if _, err = regularInstallFile(paths.Target); err != nil {
		return "", err
	}
	return u.installedVersion(ctx, paths.Target)
}

type httpStatusError struct {
	code       int
	retryAfter time.Duration
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("HTTP %d (%s)", e.code, http.StatusText(e.code))
}
func (e *httpStatusError) retryable() bool {
	return e.code == 408 || e.code == 429 || e.code >= 500 && e.code < 600
}

func responseError(resp *http.Response) *httpStatusError {
	e := &httpStatusError{code: resp.StatusCode}
	value := resp.Header.Get("Retry-After")
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds >= 0 {
		// Cap the retry delay at one day.
		e.retryAfter = time.Duration(min(seconds, 24*60*60)) * time.Second
	} else if until, err := http.ParseTime(value); err == nil {
		e.retryAfter = max(0, time.Until(until))
	}
	return e
}

func retryableRequest(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	var cert *tls.CertificateVerificationError
	if errors.As(err, &cert) {
		return false
	}
	var dns *net.DNSError
	if errors.As(err, &dns) && dns.IsNotFound {
		return false
	}
	var status *httpStatusError
	if errors.As(err, &status) {
		return status.retryable()
	}
	var network net.Error
	var op *net.OpError
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.As(err, &network) && network.Timeout() || errors.As(err, &op)
}
