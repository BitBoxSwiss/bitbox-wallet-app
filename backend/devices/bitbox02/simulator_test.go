// SPDX-License-Identifier: Apache-2.0

//go:build bitbox02_simulator

package bitbox02

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BitBoxSwiss/bitbox02-api-go/api/firmware"
	"github.com/BitBoxSwiss/bitbox02-api-go/api/firmware/mocks"
	"github.com/BitBoxSwiss/bitbox02-api-go/communication/u2fhid"
	"github.com/stretchr/testify/require"
)

type simulatorScreen struct {
	Screen, Title, Body, Recipient, Amount string
	Actions                                []string
}

type simulatorLog struct {
	mu        sync.Mutex
	raw       strings.Builder
	screens   []simulatorScreen
	jsonLines bool
	reject    func(string) bool
}

func (l *simulatorLog) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.raw.Reset()
	l.screens = nil
}

func (l *simulatorLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.raw.String()
}

func (l *simulatorLog) requireScreen(t *testing.T, legacy string, match func(simulatorScreen) bool) {
	t.Helper()
	if !l.jsonLines {
		require.Eventually(t, func() bool { return strings.Contains(l.String(), legacy) }, time.Second, 10*time.Millisecond, "missing screen %q", legacy)
		return
	}
	// The driver records the screen before sending the gesture that completes the request.
	l.mu.Lock()
	defer l.mu.Unlock()
	require.True(t, slices.ContainsFunc(l.screens, match), "missing screen %q in %s", legacy, l.raw.String())
}

func (l *simulatorLog) requireConfirm(t *testing.T, title, body string) {
	t.Helper()
	legacy := fmt.Sprintf("CONFIRM SCREEN START\nTITLE: %s\nBODY: %s\nCONFIRM SCREEN END\n", title, body)
	l.requireScreen(t, legacy, func(s simulatorScreen) bool {
		return s.Screen == "confirm" && s.Title == title && s.Body == body
	})
}

func (l *simulatorLog) requireRecipient(t *testing.T, recipient, amount string) {
	t.Helper()
	legacy := "ADDRESS: " + recipient
	if amount != "" {
		legacy = fmt.Sprintf("CONFIRM TRANSACTION ADDRESS SCREEN START\nAMOUNT: %s\n%s\nCONFIRM TRANSACTION ADDRESS SCREEN END", amount, legacy)
	}
	l.requireScreen(t, legacy, func(s simulatorScreen) bool {
		return s.Screen == "recipient" && s.Recipient == recipient && (amount == "" || s.Amount == amount)
	})
}

func (l *simulatorLog) requireAddressHidden(t *testing.T, address string) {
	t.Helper()
	// Since v9.26 the device groups addresses into blocks separated by spaces.
	require.NotContains(t, strings.ReplaceAll(l.String(), " ", ""), address)
}

func (l *simulatorLog) rejectNext(screens ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reject = func(screen string) bool {
		return len(screens) == 0 || slices.Contains(screens, screen)
	}
}

func (l *simulatorLog) record(line []byte, screen simulatorScreen) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.raw.Write(line)
	l.raw.WriteByte('\n')
	if !l.jsonLines {
		return ""
	}
	l.screens = append(l.screens, screen)
	if l.reject != nil && slices.Contains(screen.Actions, "reject") && l.reject(screen.Screen) {
		l.reject = nil
		return "reject"
	}
	if slices.Contains(screen.Actions, "accept") {
		return "accept"
	}
	return ""
}

func (l *simulatorLog) read(stdout io.Reader, input net.Conn) error {
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		var screen simulatorScreen
		if l.jsonLines {
			if err := json.Unmarshal(scanner.Bytes(), &screen); err != nil {
				return err
			}
		}
		if action := l.record(scanner.Bytes(), screen); action != "" {
			if _, err := fmt.Fprintf(input, "{\"event\":\"%s\"}\n", action); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}

func dialSimulator(t *testing.T, port string) net.Conn {
	t.Helper()
	var conn net.Conn
	var err error
	require.Eventually(t, func() bool {
		conn, err = net.Dial("tcp", "127.0.0.1:"+port)
		return err == nil
	}, 10*time.Second, 10*time.Millisecond, "connecting to simulator port %s", port)
	t.Cleanup(func() { conn.Close() })
	return conn
}

func runSimulator(t *testing.T, filename string) (*Device, *simulatorLog) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	help, _ := exec.CommandContext(ctx, filename, "--help").Output()
	require.NoError(t, ctx.Err())
	log := &simulatorLog{jsonLines: bytes.Contains(help, []byte("--input-port"))}
	cmd := exec.Command("stdbuf", "-oL", filename)
	if log.jsonLines {
		cmd = exec.Command(filename, "--nogui", "--tickless", "--preseed", "--unlock", "--input-port", "15424")
	}
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	var readers sync.WaitGroup
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		readers.Wait()
		_ = cmd.Wait()
	})
	var input net.Conn
	if log.jsonLines {
		input = dialSimulator(t, "15424")
	}
	conn := dialSimulator(t, "15423")
	require.NoError(t, conn.SetDeadline(time.Now().Add(30*time.Second)))
	readers.Go(func() {
		if err := log.read(stdout, input); err != nil {
			t.Errorf("simulator output: %v", err)
			conn.Close()
		}
	})
	const bitboxCMD = 0x80 + 0x40 + 0x01
	communication := u2fhid.NewCommunication(conn, bitboxCMD)
	version, product, _, err := firmware.Info(communication)
	require.NoError(t, err)
	return NewDevice("ID", version, product, &mocks.Config{}, communication), log
}
