/*
 * SPDX-FileCopyrightText: 2026 Luckfox Team
 *
 * SPDX-License-Identifier: Apache-2.0
 */

// Package timesync implements a minimal SNTP client (RFC 4330) that queries a
// list of NTP servers and applies the result to the system clock.
package timesync

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"syscall"
	"time"
)

const (
	// ntpPort is the standard NTP UDP port.
	ntpPort = "123"
	// packetSize is the fixed size of an SNTP v4 packet.
	packetSize = 48
	// ntpEpochDelta is the number of seconds between the NTP epoch (1900) and
	// the Unix epoch (1970).
	ntpEpochDelta = 2208988800
	// QueryTimeout bounds a single server query.
	QueryTimeout = 2 * time.Second
)

// defaultServers is the built-in server list, tried concurrently.
var defaultServers = []string{
	"time.apple.com",
	"time.aws.com",
	"time.windows.com",
	"time.google.com",
	"162.159.200.123",   // time.cloudflare.com IPv4
	"2606:4700:f1::123", // time.cloudflare.com IPv6
	"0.pool.ntp.org",
	"1.pool.ntp.org",
	"2.pool.ntp.org",
	"3.pool.ntp.org",
}

type Result struct {
	Server string
	// Time is the adjusted local time at the moment the reply was received.
	Time time.Time
	// RTT is the round trip time of the exchange.
	RTT time.Duration
}

func DefaultServers() []string {
	return append([]string(nil), defaultServers...)
}

func Query(server string, timeout time.Duration) (Result, error) {
	if timeout <= 0 {
		timeout = QueryTimeout
	}
	conn, err := net.DialTimeout("udp", net.JoinHostPort(server, ntpPort), timeout)
	if err != nil {
		return Result{}, err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		return Result{}, err
	}

	req := make([]byte, packetSize)
	// LI = 0, VN = 4, Mode = 3 (client).
	req[0] = 0x23
	sent := time.Now()
	putTimestamp(req[40:48], sent)

	if _, err := conn.Write(req); err != nil {
		return Result{}, err
	}

	resp := make([]byte, packetSize)
	n, err := conn.Read(resp)
	if err != nil {
		return Result{}, err
	}
	received := time.Now()
	if n < packetSize {
		return Result{}, fmt.Errorf("short NTP reply: %d bytes", n)
	}

	if mode := resp[0] & 0x07; mode != 4 && mode != 5 {
		return Result{}, fmt.Errorf("unexpected NTP mode: %d", mode)
	}
	if leap := resp[0] >> 6; leap == 3 {
		return Result{}, errors.New("server clock is not synchronized")
	}
	if stratum := resp[1]; stratum == 0 || stratum >= 16 {
		return Result{}, fmt.Errorf("invalid NTP stratum: %d", stratum)
	}
	// The originate timestamp must echo the transmit timestamp we sent.
	if binary.BigEndian.Uint32(resp[24:28]) != binary.BigEndian.Uint32(req[40:44]) {
		return Result{}, errors.New("NTP reply does not match request")
	}

	serverTime, err := parseTimestamp(resp[40:48])
	if err != nil {
		return Result{}, err
	}

	rtt := received.Sub(sent)
	// Adjust for the one-way delay measured in this exchange.
	adjusted := serverTime.Add(rtt / 2)
	return Result{Server: server, Time: adjusted, RTT: rtt}, nil
}

// An empty server list selects the built-in servers.
func QueryAll(servers []string, timeout time.Duration) (Result, error) {
	if len(servers) == 0 {
		servers = defaultServers
	}
	type outcome struct {
		server string
		res    Result
		err    error
	}
	ch := make(chan outcome, len(servers))
	for _, server := range servers {
		go func(server string) {
			res, err := Query(server, timeout)
			ch <- outcome{server: server, res: res, err: err}
		}(server)
	}

	var lastErr error
	for range servers {
		out := <-ch
		if out.err == nil {
			return out.res, nil
		}
		if lastErr == nil {
			lastErr = fmt.Errorf("%s: %w", out.server, out.err)
		}
	}
	if lastErr == nil {
		lastErr = errors.New("no NTP server available")
	}
	return Result{}, fmt.Errorf("all NTP servers failed: %w", lastErr)
}

func SetSystemTime(t time.Time) error {
	tv := syscall.NsecToTimeval(t.UnixNano())
	if err := syscall.Settimeofday(&tv); err != nil {
		if errors.Is(err, syscall.EPERM) {
			return fmt.Errorf("set system time: %w (root required)", err)
		}
		return fmt.Errorf("set system time: %w", err)
	}
	return nil
}

// An empty server selects the built-in server list.
func Sync(server string) (Result, error) {
	var (
		res Result
		err error
	)
	if server == "" {
		res, err = QueryAll(defaultServers, QueryTimeout)
	} else {
		res, err = Query(server, QueryTimeout)
	}
	if err != nil {
		return Result{}, err
	}
	if err := SetSystemTime(res.Time); err != nil {
		return Result{}, err
	}
	return res, nil
}

// Timestamp layout: seconds since 1900 with a 32-bit fraction.
func putTimestamp(buf []byte, t time.Time) {
	secs := uint32(t.Unix() + ntpEpochDelta)
	frac := uint32((uint64(t.Nanosecond()) << 32) / 1e9)
	binary.BigEndian.PutUint32(buf[0:4], secs)
	binary.BigEndian.PutUint32(buf[4:8], frac)
}

func parseTimestamp(buf []byte) (time.Time, error) {
	secs := binary.BigEndian.Uint32(buf[0:4])
	if secs == 0 {
		return time.Time{}, errors.New("empty NTP timestamp")
	}
	frac := binary.BigEndian.Uint32(buf[4:8])
	unixSec := int64(secs) - ntpEpochDelta
	nsec := (int64(frac) * 1e9) >> 32
	return time.Unix(unixSec, nsec).UTC(), nil
}
