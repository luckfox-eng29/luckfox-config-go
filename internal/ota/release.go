/*
 * SPDX-FileCopyrightText: 2026 Luckfox Team
 *
 * SPDX-License-Identifier: Apache-2.0
 */

package ota

import (
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
)

const (
	AppID           = "luckfox-config"
	MaxManifestSize = 64 << 10
	MaxBinarySize   = 128 << 20
)

// Manifest describes a published application release. DownloadURL and
// FallbackURLs may be relative to the product directory or absolute HTTPS URLs;
// relative references are resolved against the manifest source URL before use.
type Manifest struct {
	AppID        string            `json:"app_id"`
	Version      string            `json:"version"`
	Platform     Platform          `json:"platform"`
	DownloadURL  string            `json:"download_url"`
	FallbackURLs []string          `json:"fallback_urls,omitempty"`
	Size         int64             `json:"size"`
	SHA256       string            `json:"sha256"`
	ChangeLog    map[string]string `json:"change_log,omitempty"`
}

// ParseManifest reads and validates a size-limited release manifest.
func ParseManifest(reader io.Reader, expected Platform) (Manifest, error) {
	b, err := io.ReadAll(io.LimitReader(reader, MaxManifestSize+1))
	if err != nil {
		return Manifest{}, fmt.Errorf("read release manifest: %w", err)
	}
	if len(b) > MaxManifestSize {
		return Manifest{}, fmt.Errorf("manifest exceeds %d bytes", MaxManifestSize)
	}
	var manifest Manifest
	if err := json.Unmarshal(b, &manifest); err != nil {
		return Manifest{}, fmt.Errorf("decode release manifest: %w", err)
	}
	if err := manifest.Validate(expected); err != nil {
		return Manifest{}, err
	}
	manifest.SHA256 = strings.ToLower(manifest.SHA256)
	return manifest, nil
}

func (m Manifest) Validate(expected Platform) error {
	if err := validatePlatform(expected); err != nil {
		return err
	}
	if m.AppID != AppID {
		return fmt.Errorf("unexpected application: %q", m.AppID)
	}
	if m.Platform != expected {
		return fmt.Errorf("release platform %q does not match %q", m.Platform, expected)
	}
	if err := ValidateReleaseVersion(m.Version); err != nil {
		return err
	}
	if m.Size <= 0 || m.Size > MaxBinarySize {
		return fmt.Errorf("invalid binary size: %d", m.Size)
	}
	hash, err := hex.DecodeString(m.SHA256)
	if err != nil || len(hash) != sha256.Size {
		return fmt.Errorf("release SHA256 must contain 64 hexadecimal characters")
	}
	if len(m.FallbackURLs) >= MaxSources {
		return fmt.Errorf("at most %d binary fallback URLs allowed", MaxSources-1)
	}
	seen := make(map[string]bool)
	for _, address := range append([]string{m.DownloadURL}, m.FallbackURLs...) {
		if err := validateBinaryReference(address); err != nil {
			return err
		}
		if seen[address] {
			return fmt.Errorf("duplicate binary URL: %q", address)
		}
		seen[address] = true
	}
	return nil
}

// ResolveURLs converts relative binary references into absolute HTTPS URLs
// rooted at the product directory of the manifest source URL.
func (m *Manifest) ResolveURLs(manifestURL string) error {
	var base *url.URL
	resolve := func(reference string) (string, error) {
		ref, err := url.Parse(reference)
		if err != nil {
			return "", fmt.Errorf("invalid binary URL %q: %w", reference, err)
		}
		if ref.IsAbs() {
			if err := ValidateHTTPSURL(reference); err != nil {
				return "", err
			}
			return reference, nil
		}
		if base == nil {
			base, err = productBaseURL(manifestURL, m.AppID)
			if err != nil {
				return "", err
			}
		}
		address := base.ResolveReference(ref).String()
		if err := ValidateHTTPSURL(address); err != nil {
			return "", err
		}
		return address, nil
	}
	var err error
	if m.DownloadURL, err = resolve(m.DownloadURL); err != nil {
		return err
	}
	for i, reference := range m.FallbackURLs {
		if m.FallbackURLs[i], err = resolve(reference); err != nil {
			return err
		}
	}
	return nil
}

func validateBinaryReference(address string) error {
	if address == "" {
		return errors.New("binary URL is empty")
	}
	ref, err := url.Parse(address)
	if err != nil {
		return fmt.Errorf("invalid binary URL %q: %w", address, err)
	}
	if ref.IsAbs() {
		return ValidateHTTPSURL(address)
	}
	if strings.HasPrefix(address, "/") || ref.Host != "" || ref.Scheme != "" || ref.Fragment != "" {
		return fmt.Errorf("binary URL must be an absolute HTTPS URL or a relative path: %q", address)
	}
	return nil
}

func productBaseURL(manifestURL, appID string) (*url.URL, error) {
	if err := ValidateHTTPSURL(manifestURL); err != nil {
		return nil, err
	}
	parsed, err := url.Parse(manifestURL)
	if err != nil {
		return nil, fmt.Errorf("invalid manifest URL %q: %w", manifestURL, err)
	}
	segments := strings.Split(strings.TrimSuffix(parsed.Path, "/"), "/")
	index := -1
	for i := len(segments) - 1; i >= 0; i-- {
		if segments[i] == appID {
			index = i
			break
		}
	}
	if index < 0 {
		return nil, fmt.Errorf("manifest URL %q does not contain product directory %q", manifestURL, appID)
	}
	base := *parsed
	base.Path = strings.Join(segments[:index+1], "/") + "/"
	base.RawPath = ""
	base.RawQuery = ""
	base.Fragment = ""
	return &base, nil
}

func (m Manifest) IsNewerThan(current string) (bool, error) {
	if current == "dev" {
		return false, ErrUnknownCurrentVersion
	}
	order, err := CompareVersions(m.Version, current)
	return order > 0, err
}

// ErrUnknownCurrentVersion indicates an unordered development version.
var ErrUnknownCurrentVersion = errors.New("current development version cannot be ordered")

var releasePattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

type releaseVersion struct {
	core []string
	pre  []string
}

func numeric(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s != ""
}

func parseVersion(value string) (releaseVersion, error) {
	if len(value) > 256 || !releasePattern.MatchString(value) {
		return releaseVersion{}, fmt.Errorf("invalid release version %q; expected vMAJOR.MINOR.PATCH", value)
	}
	base, _, _ := strings.Cut(value[1:], "+")
	core, pre, hasPre := strings.Cut(base, "-")
	result := releaseVersion{core: strings.Split(core, ".")}
	for _, part := range result.core {
		if len(part) > 1 && part[0] == '0' {
			return releaseVersion{}, fmt.Errorf("leading zero in release version %q", value)
		}
	}
	if hasPre {
		result.pre = strings.Split(pre, ".")
		for _, part := range result.pre {
			if numeric(part) && len(part) > 1 && part[0] == '0' {
				return releaseVersion{}, fmt.Errorf("leading zero in prerelease %q", value)
			}
		}
	}
	return result, nil
}

func ValidateReleaseVersion(value string) error { _, err := parseVersion(value); return err }

func compareNumeric(a, b string) int {
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return strings.Compare(a, b)
}

// CompareVersions returns -1, 0 or 1 according to semantic version precedence.
func CompareVersions(a, b string) (int, error) {
	av, err := parseVersion(a)
	if err != nil {
		return 0, err
	}
	bv, err := parseVersion(b)
	if err != nil {
		return 0, err
	}
	for i := range av.core {
		if c := compareNumeric(av.core[i], bv.core[i]); c != 0 {
			return c, nil
		}
	}
	if len(av.pre) == 0 && len(bv.pre) == 0 {
		return 0, nil
	}
	if len(av.pre) == 0 {
		return 1, nil
	}
	if len(bv.pre) == 0 {
		return -1, nil
	}
	for i := 0; i < len(av.pre) && i < len(bv.pre); i++ {
		x, y := av.pre[i], bv.pre[i]
		xn, yn := numeric(x), numeric(y)
		var c int
		switch {
		case xn && yn:
			c = compareNumeric(x, y)
		case xn:
			c = -1
		case yn:
			c = 1
		default:
			c = strings.Compare(x, y)
		}
		if c != 0 {
			return c, nil
		}
	}
	if len(av.pre) < len(bv.pre) {
		return -1, nil
	}
	if len(av.pre) > len(bv.pre) {
		return 1, nil
	}
	return 0, nil
}

// InspectBinary validates application build settings and returns its embedded version.
func InspectBinary(path string, platform Platform) (string, error) {
	if err := validatePlatform(platform); err != nil {
		return "", err
	}
	file, err := elf.Open(path)
	if err != nil {
		return "", fmt.Errorf("invalid ELF: %w", err)
	}
	defer file.Close()
	machine, class := elf.EM_ARM, elf.ELFCLASS32
	arch := "arm"
	if platform == PlatformARM64 {
		machine, class = elf.EM_AARCH64, elf.ELFCLASS64
		arch = "arm64"
	}
	if file.Machine != machine || file.Class != class || file.Data != elf.ELFDATA2LSB || file.Type != elf.ET_EXEC {
		return "", errors.New("incompatible ELF binary")
	}
	for _, p := range file.Progs {
		if p.Type == elf.PT_INTERP {
			return "", errors.New("expected a static binary")
		}
	}
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return "", err
	}
	settings := make(map[string]string)
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}
	if info.Path != "luckfox-config/cmd/luckfox-config" || settings["GOOS"] != "linux" || settings["GOARCH"] != arch || settings["CGO_ENABLED"] != "0" {
		return "", errors.New("unexpected application build settings")
	}
	if arch == "arm" && settings["GOARM"] != "7" {
		return "", errors.New("expected ARMv7 binary")
	}
	if arch == "arm64" && settings["GOARM64"] != "v8.0" {
		return "", errors.New("expected ARM64 v8.0 binary")
	}

	fields := strings.Fields(settings["-ldflags"])
	embedded := ""
	for i, field := range fields {
		assignment := ""
		if field == "-X" && i+1 < len(fields) {
			assignment = fields[i+1]
		}
		if strings.HasPrefix(field, "-X=") {
			assignment = strings.TrimPrefix(field, "-X=")
		}
		if strings.HasPrefix(assignment, "luckfox-config/internal/version.Version=") {
			embedded = strings.TrimPrefix(assignment, "luckfox-config/internal/version.Version=")
		}
	}
	return embedded, nil
}
