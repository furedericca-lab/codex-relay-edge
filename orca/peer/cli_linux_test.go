//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Real CLI, real sockets/TLS, synthetic credentials and RS. Never assume that a
// peer already listening on the fixed port is ours: only send requests after
// our child reports Ready. The external-binary option tests the packaged build.
func TestHeadlessCLIProcess(t *testing.T) {
	bin := os.Getenv("ORCA_TEST_HEADLESS_PEER")
	if bin == "" {
		bin = filepath.Join(t.TempDir(), "codex-relay-peer")
		build := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-mod=readonly", "-o", bin, ".")
		if b, e := build.CombinedOutput(); e != nil {
			t.Fatalf("build peer: %v: %s", e, b)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	home := t.TempDir()
	const model = "Bearer headless-fixture-model-credential"
	const modelEnv = "HEADLESS_TEST_MODEL"
	const text = ": pulse\r\n\r\nevent: response.output_text.delta\r\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"λ\"}\r\n\r\n"
	const term = "event: response.completed\ndata: {\"type\":\"response.completed\"}\n\ndata: [DONE]\n\n"
	const msg = "{\"input\":\"model request\"}"
	var bad atomic.Bool
	var probes, success, cut atomic.Int32
	var release = make(chan struct{})
	interrupted := make(chan struct{})
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.Header.Get("X-Relay-Key") != fixtureKey {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":{"code":"RELAY_UNAUTHORIZED"}}`)
			return
		}
		if q.Method == "HEAD" && q.URL.Path == "/v1/compress/models" {
			if q.Header.Get("Authorization") != "" || q.Header.Get("X-Relay-Probe") != "GET" || q.Header.Get("X-Relay-Codec") != codec {
				bad.Store(true)
			}
			probes.Add(1)
			w.Header().Set("X-Relay-Hit", "0")
			w.Header().Set("X-Relay-Codec", codec)
			w.WriteHeader(204)
			return
		}
		if q.Header.Get("Authorization") != model {
			w.WriteHeader(403)
			fmt.Fprint(w, `{"error":{"code":"MODEL_AUTH_DENIED"}}`)
			return
		}
		b, e := io.ReadAll(q.Body)
		if e != nil || q.Method != "POST" || q.URL.Path != "/v1/compress/responses" || q.Header.Get("X-Relay-Codec") != codec || q.Header.Get("X-Relay-Id") != digest([]byte(msg)) || !bytes.Equal(plainFrame(t, b), []byte(msg)) {
			bad.Store(true)
			w.WriteHeader(500)
			return
		}
		setOut(w, "text/event-stream")
		if q.URL.Query().Get("cut") == "1" {
			cut.Add(1)
			b := zipped(t, []byte(text+term), nil)
			w.Write(b[:len(b)-2])
			return
		}
		stopActive := q.URL.Query().Get("stopActive") == "1"
		if !stopActive {
			success.Add(1)
		}
		enc, e := zstd.NewWriter(w, zstd.WithEncoderCRC(true), zstd.WithEncoderConcurrency(1))
		if e != nil {
			bad.Store(true)
			return
		}
		defer enc.Close()
		if _, e = io.WriteString(enc, text); e != nil {
			bad.Store(true)
			return
		}
		if e = enc.Flush(); e != nil {
			bad.Store(true)
			return
		}
		w.(http.Flusher).Flush()
		if stopActive {
			select {
			case <-q.Context().Done():
				close(interrupted)
			case <-ctx.Done():
			}
			return
		}
		select {
		case <-release:
		case <-ctx.Done():
			return
		case <-q.Context().Done():
			return
		}
		io.WriteString(enc, term)
	}))
	defer tls.Close()
	ca := filepath.Join(t.TempDir(), "test-ca.crt")
	if e := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tls.Certificate().Raw}), 0600); e != nil {
		t.Fatal(e)
	}
	env := []string{"HOME=" + home, "CODEX_HOME=" + home, "PATH=" + os.Getenv("PATH"), "SSL_CERT_FILE=" + ca, "NO_PROXY=*", "HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1"}
	const config = "model = \"leave-this-alone\"\n"
	if e := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0600); e != nil {
		t.Fatal(e)
	}
	command := func(key string, options ...string) *exec.Cmd {
		args := append([]string{"run", "--remote", tls.URL, "--key-stdin", "--model-env", modelEnv}, options...)
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = env
		cmd.Stdin = strings.NewReader(key + "\n")
		return cmd
	}
	nolog := func(b []byte) {
		t.Helper()
		if bytes.Contains(b, []byte(fixtureKey)) || bytes.Contains(b, []byte("headless-fixture-model-credential")) {
			t.Fatal("credential exposed in output")
		}
	}
	checkFail := func(cmd *exec.Cmd, expected string) {
		t.Helper()
		b, e := cmd.CombinedOutput()
		nolog(b)
		if e == nil || !bytes.Contains(b, []byte(expected)) {
			t.Fatalf("wanted %q, got exit=%v output=%s", expected, e, b)
		}
	}
	// Bad pairing makes no model call and installs no profile.
	checkFail(command(strings.Repeat("w", 32)), "pair_auth_failed")
	if _, e := os.Lstat(filepath.Join(home, profileName)); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("profile written before successful pairing")
	}
	checkFail(command(fixtureKey, "--unknown="+fixtureKey), "Usage")
	plain := command(fixtureKey)
	plain.Stdin = nil
	checkFail(plain, "pipe")
	wrong := command(fixtureKey)
	wrong.Args = []string{bin, "run", "--remote", tls.URL}
	checkFail(wrong, "no interactive terminal")
	type process struct {
		cmd  *exec.Cmd
		done chan error
		log  chan []byte
	}
	launch := func() *process {
		t.Helper()
		cmd := command(fixtureKey)
		p, e := cmd.StderrPipe()
		if e != nil {
			t.Fatal(e)
		}
		if e = cmd.Start(); e != nil {
			t.Fatal(e)
		}
		ready := make(chan bool, 1)
		rc := make(chan error, 1)
		logs := make(chan []byte, 1)
		go func() {
			var b bytes.Buffer
			s := bufio.NewScanner(p)
			seen := false
			for s.Scan() {
				b.WriteString(s.Text() + "\n")
				if !seen && strings.Contains(s.Text(), "Ready on http://"+localAddr) {
					seen = true
					ready <- true
				}
			}
			if !seen {
				ready <- false
			}
			logs <- b.Bytes()
			rc <- cmd.Wait()
		}()
		t.Cleanup(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		})
		select {
		case ok := <-ready:
			if !ok {
				b := <-logs
				nolog(b)
				t.Fatalf("peer never ready: %s", b)
			}
		case <-ctx.Done():
			t.Fatal("peer startup timed out")
		}
		return &process{cmd, rc, logs}
	}
	shutdown := func(p *process) {
		t.Helper()
		if e := p.cmd.Process.Signal(syscall.SIGTERM); e != nil {
			t.Fatal(e)
		}
		select {
		case e := <-p.done:
			if e != nil {
				t.Fatal(e)
			}
		case <-ctx.Done():
			t.Fatal("shutdown timed out")
		}
		nolog(<-p.log)
	}
	proc := launch()
	// Second peer must not read the key, probe, replace the existing process, or write its own profile.
	other := command(fixtureKey)
	otherDir := t.TempDir()
	other.Env = append(other.Env, "CODEX_HOME="+otherDir)
	checkFail(other, "cannot bind")
	if files, _ := os.ReadDir(otherDir); len(files) != 0 {
		t.Fatal("conflicted start wrote files")
	}
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	send := func(suffix, auth string) (*http.Response, error) {
		q, _ := http.NewRequestWithContext(ctx, "POST", "http://"+localAddr+"/v1/compress/responses"+suffix, strings.NewReader(msg))
		q.Header.Set("Content-Type", "application/json")
		q.Header.Set("Authorization", auth)
		q.Header.Set("X-Relay-Key", "ignored-incoming-fake")
		return client.Do(q)
	}
	if s, e := send("", "Bearer wrong-fixture"); e != nil {
		t.Fatal(e)
	} else {
		io.Copy(io.Discard, s.Body)
		s.Body.Close()
		if s.StatusCode != 403 {
			t.Fatal("wrong model auth allowed")
		}
	}
	s, e := send("", model)
	if e != nil {
		t.Fatal(e)
	}
	if s.StatusCode != 200 || s.Header.Get("Content-Type") != "text/event-stream" || s.Header.Get("X-Relay-Key") != "" {
		t.Fatal("response metadata mismatch")
	}
	first := make([]byte, len(text))
	if _, e = io.ReadFull(s.Body, first); e != nil || string(first) != text {
		t.Fatalf("SSE did not stream before upstream completion: %v", e)
	}
	close(release)
	last, e := io.ReadAll(s.Body)
	s.Body.Close()
	if e != nil || string(last) != term {
		t.Fatal("SSE did not round-trip byte for byte")
	}
	s, e = send("?cut=1", model)
	var partial []byte
	if e == nil {
		partial, e = io.ReadAll(s.Body)
		s.Body.Close()
	}
	if e == nil || bytes.Contains(partial, []byte("response.completed")) || bytes.Contains(partial, []byte("[DONE]")) {
		t.Fatal("truncated frame fabricated or exposed a success terminal")
	}
	shutdown(proc)
	l, e := net.Listen("tcp4", localAddr)
	if e != nil {
		t.Fatal("port was not released")
	}
	l.Close()
	restarted := launch()
	active, e := send("?stopActive=1", model)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = io.ReadFull(active.Body, first); e != nil || string(first) != text {
		t.Fatal("no active stream before stop")
	}
	shutdown(restarted)
	partial, e = io.ReadAll(active.Body)
	active.Body.Close()
	// A cancelled stream can end as EOF or a transport error, depending on which side closes first.
	// No new SSE data may be sent; independently verify cancellation reached the active RS request.
	if len(partial) != 0 {
		t.Fatalf("stopping the stream emitted %d unexpected bytes", len(partial))
	}
	select {
	case <-interrupted:
	case <-ctx.Done():
		t.Fatal("upstream did not observe cancellation")
	}
	if probes.Load() != 2 || success.Load() != 1 || cut.Load() != 1 || bad.Load() {
		t.Fatalf("fixture mismatch: probes=%d success=%d cut=%d", probes.Load(), success.Load(), cut.Load())
	}
	files, e := os.ReadDir(home)
	if e != nil || len(files) != 2 {
		t.Fatal("unexpected disk state")
	}
	for _, f := range files {
		b, e := os.ReadFile(filepath.Join(home, f.Name()))
		if e != nil {
			t.Fatal(e)
		}
		nolog(b)
		if f.Name() == "config.toml" && string(b) != config {
			t.Fatal("global config modified")
		}
	}
	t.Logf("loopback + TLS mock; verified one incremental %d-byte SSE and withheld both success terminals on a cut; SIGTERM/restart released port", len(text+term))
}
