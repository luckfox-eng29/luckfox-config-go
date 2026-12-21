/*
 * SPDX-FileCopyrightText: 2026 Luckfox Team
 *
 * SPDX-License-Identifier: Apache-2.0
 */

package ota

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
)

// Config holds OTA update channels. The update target is always the running program.
type Config struct {
	Channels map[Platform]Channel `json:"channels"`
}

func DefaultConfig() Config {
	return Config{
		Channels: map[Platform]Channel{
			PlatformARMv7: {ManifestURLs: []string{
				"https://luckfoxtech.github.io/luckfox-config-go/luckfox-config/armv7/latest.json",
				"https://luckfox-eng29.github.io/luckfox-config-go/luckfox-config/armv7/latest.json",
			}},
			PlatformARM64: {ManifestURLs: []string{
				"https://luckfoxtech.github.io/luckfox-config-go/luckfox-config/arm64/latest.json",
				"https://luckfox-eng29.github.io/luckfox-config-go/luckfox-config/arm64/latest.json",
			}},
		},
	}
}

type Paths struct {
	Target string
	Backup string
	State  string
	Lock   string
}

func (c Config) Paths() (Paths, error) {
	target, err := runningExecutable()
	if err != nil {
		return Paths{}, err
	}
	return Paths{
		Target: target,
		Backup: target + ".previous",
		State:  target + ".ota-state.json",
		Lock:   target + ".ota-lock",
	}, nil
}

func runningExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate running program: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return "", fmt.Errorf("resolve running program path: %w", err)
	}
	target := filepath.Clean(resolved)
	if !filepath.IsAbs(target) {
		return "", fmt.Errorf("running program path must be absolute: %q", target)
	}
	if target == string(filepath.Separator) {
		return "", errors.New("running program path must identify a binary")
	}
	return target, nil
}

type Platform string

const (
	PlatformARMv7 Platform = "linux-armv7"
	PlatformARM64 Platform = "linux-arm64"
	MaxSources             = 4
)

// Channel lists manifest URLs in priority order.
type Channel struct {
	ManifestURLs []string `json:"manifest_urls"`
}

func PlatformForGOARCH(arch string) (Platform, error) {
	switch arch {
	case "arm":
		return PlatformARMv7, nil
	case "arm64":
		return PlatformARM64, nil
	default:
		return "", fmt.Errorf("unsupported OTA architecture: %q", arch)
	}
}

func CurrentPlatform() (Platform, error) { return PlatformForGOARCH(runtime.GOARCH) }

func validatePlatform(platform Platform) error {
	if platform != PlatformARMv7 && platform != PlatformARM64 {
		return fmt.Errorf("unsupported OTA platform: %q", platform)
	}
	return nil
}

// ValidateHTTPSURL validates an absolute HTTPS URL without credentials or a fragment.
func ValidateHTTPSURL(address string) error {
	u, err := url.Parse(address)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("OTA URL must be absolute HTTPS without credentials or fragment: %q", address)
	}
	return nil
}

func (c Config) ChannelFor(platform Platform) (Channel, error) {
	if err := validatePlatform(platform); err != nil {
		return Channel{}, err
	}
	channel, ok := c.Channels[platform]
	if !ok || len(channel.ManifestURLs) == 0 {
		return Channel{}, fmt.Errorf("no manifest URLs configured for %s", platform)
	}
	if len(channel.ManifestURLs) > MaxSources {
		return Channel{}, fmt.Errorf("at most %d manifest URLs allowed", MaxSources)
	}
	seen := make(map[string]bool)
	for _, address := range channel.ManifestURLs {
		if err := ValidateHTTPSURL(address); err != nil {
			return Channel{}, err
		}
		if seen[address] {
			return Channel{}, fmt.Errorf("duplicate manifest URL: %q", address)
		}
		seen[address] = true
	}
	return Channel{ManifestURLs: append([]string(nil), channel.ManifestURLs...)}, nil
}
