/**
# SPDX-FileCopyrightText: Copyright (c) NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
**/

package container

import (
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The mock writes on accept like containerd's gRPC server does: the PID lookup
// reads the peer credentials from that first write.
func startMockServer(t *testing.T) string {
	t.Helper()

	socket := filepath.Join(t.TempDir(), "mock.sock")
	listener, err := net.Listen("unix", socket)
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = conn.Write([]byte("\x00\x00\x00\x04\x00\x00\x00\x00\x00"))
				_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
				buf := make([]byte, 64)
				_, _ = conn.Read(buf)
			}(conn)
		}
	}()

	return socket
}

func TestGetDaemonPid(t *testing.T) {
	socket := startMockServer(t)

	pid, err := getDaemonPid(socket)
	require.NoError(t, err)
	require.Equal(t, os.Getpid(), pid)
}

// TestGetDaemonPidNeverZero is a regression test for resolving pid 0 from
// data the server queued before SO_PASSCRED was enabled.
func TestGetDaemonPidNeverZero(t *testing.T) {
	socket := startMockServer(t)

	for i := range 200 {
		pid, err := getDaemonPid(socket)
		require.NoError(t, err, "attempt %d", i)
		require.Equal(t, os.Getpid(), pid, "attempt %d", i)
	}
}

// TestGetDaemonPidFromServerThatReadsFirst is a regression test for cri-o,
// whose cmux listener writes nothing until it has read the client's HTTP/2
// preface and SETTINGS frame; the lookup used to block on its read forever.
func TestGetDaemonPidFromServerThatReadsFirst(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "reads-first.sock")
	listener, err := net.Listen("unix", socket)
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
				clientStart := make([]byte, len(socketMessageToGetPID))
				if _, err := io.ReadFull(conn, clientStart); err != nil || string(clientStart) != socketMessageToGetPID {
					return
				}
				_, _ = conn.Write([]byte("\x00\x00\x00\x04\x00\x00\x00\x00\x00"))
				_, _ = conn.Read(make([]byte, 64))
			}(conn)
		}
	}()

	pid, err := getDaemonPid(socket)
	require.NoError(t, err)
	require.Equal(t, os.Getpid(), pid)
}

func TestGetDaemonPidErrors(t *testing.T) {
	testCases := map[string]struct {
		socket        func(t *testing.T) string
		expectedError string
	}{
		"missing socket": {
			socket: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "missing.sock")
			},
			expectedError: "unable to dial",
		},
		"server closes its write side without writing": {
			socket: func(t *testing.T) string {
				socket := filepath.Join(t.TempDir(), "closing.sock")
				listener, err := net.Listen("unix", socket)
				require.NoError(t, err)
				t.Cleanup(func() { _ = listener.Close() })
				go func() {
					for {
						conn, err := listener.Accept()
						if err != nil {
							return
						}
						_ = conn.(*net.UnixConn).CloseWrite()
						_, _ = io.Copy(io.Discard, conn)
						_ = conn.Close()
					}
				}()
				return socket
			},
			expectedError: "unable to ReadMsgUnix",
		},
		"server never writes": {
			socket: func(t *testing.T) string {
				socket := filepath.Join(t.TempDir(), "silent.sock")
				listener, err := net.Listen("unix", socket)
				require.NoError(t, err)
				t.Cleanup(func() { _ = listener.Close() })
				go func() {
					for {
						conn, err := listener.Accept()
						if err != nil {
							return
						}
						t.Cleanup(func() { _ = conn.Close() })
					}
				}()
				return socket
			},
			expectedError: "i/o timeout",
		},
	}

	for description, tc := range testCases {
		t.Run(description, func(t *testing.T) {
			pid, err := getDaemonPid(tc.socket(t))
			require.ErrorContains(t, err, tc.expectedError)
			require.Zero(t, pid)
		})
	}
}

func TestSignalDaemonSendsSIGHUPToSocketServer(t *testing.T) {
	socket := startMockServer(t)

	receivedSignals := make(chan os.Signal, 1)
	signal.Notify(receivedSignals, syscall.SIGHUP)
	t.Cleanup(func() { signal.Stop(receivedSignals) })

	require.NoError(t, SignalDaemon("mock", socket))

	select {
	case receivedSignal := <-receivedSignals:
		require.Equal(t, syscall.SIGHUP, receivedSignal)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SIGHUP")
	}
}
