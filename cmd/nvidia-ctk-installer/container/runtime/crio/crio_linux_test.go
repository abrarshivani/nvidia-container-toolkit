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

package crio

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

	"github.com/NVIDIA/nvidia-container-toolkit/cmd/nvidia-ctk-installer/container"
)

// Like cri-o's cmux listener, the mock writes nothing until it has read an
// HTTP/2 client preface; the PID lookup reads the peer credentials from its reply.
func startMockCrioServer(t *testing.T) string {
	t.Helper()

	socket := filepath.Join(t.TempDir(), "crio.sock")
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
				http2ClientPreface := "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"
				receivedPreface := make([]byte, len(http2ClientPreface))
				if _, err := io.ReadFull(conn, receivedPreface); err != nil || string(receivedPreface) != http2ClientPreface {
					return
				}
				_, _ = conn.Write([]byte("\x00\x00\x00\x04\x00\x00\x00\x00\x00"))
				_, _ = conn.Read(make([]byte, 64))
			}(conn)
		}
	}()

	return socket
}

func TestRestartCrioWithSignalSendsSIGHUP(t *testing.T) {
	socket := startMockCrioServer(t)

	receivedSignals := make(chan os.Signal, 1)
	signal.Notify(receivedSignals, syscall.SIGHUP)
	t.Cleanup(func() { signal.Stop(receivedSignals) })

	err := RestartCrio(&container.Options{
		RestartMode: "signal",
		Socket:      socket,
	})
	require.NoError(t, err)

	select {
	case receivedSignal := <-receivedSignals:
		require.Equal(t, syscall.SIGHUP, receivedSignal)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SIGHUP")
	}
}
