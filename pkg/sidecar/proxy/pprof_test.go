/*
Copyright 2026 The llm-d Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package proxy

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"
)

func TestDebugPprofPortFlag(t *testing.T) {
	opts := NewOptions()
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	opts.AddFlags(fs)
	require.NoError(t, fs.Parse([]string{}))
	require.Equal(t, 0, opts.DebugPprofPort, "pprof must be disabled by default")

	opts = NewOptions()
	fs = pflag.NewFlagSet("test", pflag.ContinueOnError)
	opts.AddFlags(fs)
	require.NoError(t, fs.Parse([]string{"--debug-pprof-port=6060"}))
	require.Equal(t, 6060, opts.DebugPprofPort)
}

func TestStartDebugPprofServesGoroutineDump(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &Server{config: Config{DebugPprofPort: port}, logger: logr.Discard()}
	s.startDebugPprof(ctx)

	url := fmt.Sprintf("http://127.0.0.1:%d/debug/pprof/goroutine?debug=1", port)
	var resp *http.Response
	require.Eventually(t, func() bool {
		resp, err = http.Get(url) //nolint:gosec // fixed localhost URL in test
		return err == nil
	}, 5*time.Second, 50*time.Millisecond, "pprof endpoint did not come up")
	defer func() { _ = resp.Body.Close() }()

	require.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Contains(t, string(body), "goroutine")
}

func TestStartDebugPprofDisabledByDefault(t *testing.T) {
	s := &Server{config: Config{}, logger: logr.Discard()}
	// Port 0 means disabled: must return immediately without starting anything.
	s.startDebugPprof(context.Background())
}
