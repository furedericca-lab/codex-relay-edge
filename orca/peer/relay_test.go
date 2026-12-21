package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"github.com/klauspost/compress/zstd"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var fixtureKey = strings.Repeat("f", 32)
var eventFixture = []byte(": heartbeat\r\n\r\nevent: response.output_text.delta\rdata: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\r\rdata: {\"type\":\"response.completed\"}\n\ndata: [DONE]\n\n")

func zipped(t *testing.T, b, dict []byte) []byte {
	t.Helper()
	o := []zstd.EOption{zstd.WithEncoderCRC(true), zstd.WithEncoderConcurrency(1), zstd.WithSingleSegment(true)}
	if len(dict) > 0 {
		o = append(o, zstd.WithEncoderDictRaw(0, dict))
	}
	enc, e := zstd.NewWriter(nil, o...)
	if e != nil {
		t.Fatal(e)
	}
	defer enc.Close()
	return enc.EncodeAll(b, nil)
}
func plainFrame(t *testing.T, b []byte) []byte {
	t.Helper()
	d, e := zstd.NewReader(nil)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	p, e := d.DecodeAll(b, nil)
	if e != nil {
		t.Error(e)
	}
	return p
}
func relayTest(t *testing.T, h http.HandlerFunc) (*Relay, *httptest.Server) {
	t.Helper()
	s := httptest.NewTLSServer(h)
	t.Cleanup(s.Close)
	r, e := newRelay(Config{s.URL + "/v1/compress", fixtureKey, 1}, s.Client())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = r.encoder.Close() })
	return r, s
}
func sendLocal(r *Relay, method, path string, body []byte, headers map[string]string) (w *httptest.ResponseRecorder, aborted bool) {
	q := httptest.NewRequest(method, path, bytes.NewReader(body))
	q.Host = localAddr
	q.Header.Set("Content-Type", "application/json")
	q.Header.Set("Authorization", "Bearer model-fixture")
	for k, v := range headers {
		q.Header.Set(k, v)
	}
	w = httptest.NewRecorder()
	defer func() {
		if x := recover(); x != nil {
			if x != http.ErrAbortHandler {
				panic(x)
			}
			aborted = true
		}
	}()
	r.ServeHTTP(w, q)
	return
}
func setOut(w http.ResponseWriter, media string) {
	w.Header().Set("Content-Type", "application/zstd")
	w.Header().Set("X-Relay-Content-Type", media)
	w.Header().Set("X-Relay-Codec", codec)
}
func TestWireReplayPrefixMissDictionaryIsolation(t *testing.T) {
	var prior []byte
	var responseBase []byte
	var errMsg string
	var sizes []int
	var prefixes, models int
	var miss, usedDict bool
	r, _ := relayTest(t, func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path != "/v1/compress/responses" || q.Header.Get("X-Relay-Key") != fixtureKey || q.Header.Get("Authorization") == "" || q.Header.Get("X-Relay-Codec") != codec || q.Header.Get("Content-Encoding") != "" {
			errMsg = "peer headers/target"
			w.WriteHeader(500)
			return
		}
		b, _ := io.ReadAll(q.Body)
		sizes = append(sizes, len(b))
		var payload []byte
		if q.Header.Get("X-Relay-Base") != "" {
			prefixes++
			if miss {
				w.Header().Set("X-Relay-Codec", codec)
				w.Header().Set("X-Relay-Hit", "0")
				w.WriteHeader(409)
				miss = false
				return
			}
			var n int
			fmt.Sscan(q.Header.Get("X-Relay-Prefix"), &n)
			if digest(prior) != q.Header.Get("X-Relay-Base") || n > len(prior) || n < minPrefix {
				errMsg = "invalid prefix"
				return
			}
			payload = append(payload, prior[:n]...)
		}
		if len(b) > 0 {
			payload = append(payload, plainFrame(t, b)...)
		}
		if digest(payload) != q.Header.Get("X-Relay-Id") {
			errMsg = "bad payload"
			return
		}
		prior = payload
		models++
		dict := dictionary(payload)
		if d := q.Header.Get("X-Relay-Dict"); d != "" {
			if d != digest(responseBase) {
				errMsg = "wrong response dictionary"
				return
			}
			dict = dictionary(responseBase)
			w.Header().Set("X-Relay-Dict", d)
			usedDict = true
		}
		setOut(w, "text/event-stream")
		w.Header().Set("X-Relay-Remember", "1")
		w.Write(zipped(t, eventFixture, dict))
		responseBase = eventFixture
	})
	a := make([]byte, 30000)
	rand.New(rand.NewSource(42)).Read(a)
	b := append(append([]byte{}, a...), []byte("next")...)
	for i, p := range [][]byte{a, b, append(append([]byte{}, b...), 'x'), a} {
		if i == 2 {
			miss = true
		}
		hs := map[string]string{"X-Relay-Key": "untrusted-local-header"}
		if i == 3 {
			hs["Authorization"] = "Bearer model-other"
		}
		w, cut := sendLocal(r, "POST", "/v1/compress/responses", p, hs)
		if cut || w.Code != 200 || !bytes.Equal(w.Body.Bytes(), eventFixture) {
			t.Fatalf("round %d: code=%d, aborted=%t, fixture=%t, err=%s", i, w.Code, cut, bytes.Equal(w.Body.Bytes(), eventFixture), errMsg)
		}
		if w.Header().Get("X-Relay-Key") != "" || w.Header().Get("X-Relay-Dict") != "" {
			t.Fatal("leaked transport header")
		}
	}
	if errMsg != "" || models != 4 || prefixes != 2 || !usedDict || len(sizes) != 5 || sizes[1] >= sizes[0]/10 || sizes[3] <= sizes[2] {
		t.Fatalf("err=%s models=%d prefix=%d dict=%t sizes=%v", errMsg, models, prefixes, usedDict, sizes)
	}
	s := r.stats.view(1, "state")
	if s.Total != 4 || s.Retry != 1 || s.Waiting+s.Streaming != 0 || !hasEvent(s, "first_text") {
		t.Fatalf("wrong stats %+v", s)
	}
	t.Logf("zstd request-body bytes: first=%d incremental=%d miss-offer=%d full-replay=%d changed-identity=%d (not packet totals)", sizes[0], sizes[1], sizes[2], sizes[3], sizes[4])
}
func hasEvent(s State, k string) bool {
	for _, e := range s.Events {
		if e.Event == k {
			return true
		}
	}
	return false
}
func TestFrameAndTruncation(t *testing.T) {
	good := zipped(t, eventFixture, nil)
	for _, v := range []struct {
		name string
		b    []byte
		ok   bool
	}{{"clean", good, true}, {"tail-cut", good[:len(good)-1], false}, {"concat", append(append([]byte{}, good...), good...), false}, {"empty", nil, false}, {"corrupt", func() []byte { x := append([]byte{}, good...); x[len(x)-1] ^= 1; return x }(), false}} {
		t.Run(v.name, func(t *testing.T) {
			r, _ := relayTest(t, func(w http.ResponseWriter, q *http.Request) { setOut(w, "text/event-stream"); w.Write(v.b) })
			w, cut := sendLocal(r, "GET", "/v1/compress/responses", nil, nil)
			if v.ok {
				if cut || !bytes.Equal(w.Body.Bytes(), eventFixture) {
					t.Fatal("bad clean frame")
				}
			} else if !cut || strings.Contains(w.Body.String(), "response.completed") || strings.Contains(w.Body.String(), "[DONE]") {
				t.Fatalf("truncation not fail closed: %t %d", cut, w.Body.Len())
			}
		})
	}
}
func TestIncrementalEventFraming(t *testing.T) {
	for step := 1; step < 18; step++ {
		w := httptest.NewRecorder()
		first := 0
		f := &flowWriter{dst: w, observe: true, onText: func() { first++ }}
		for i := 0; i < len(eventFixture); i += step {
			_, e := f.Write(eventFixture[i:min(i+step, len(eventFixture))])
			if e != nil {
				t.Fatal(e)
			}
		}
		if strings.Contains(w.Body.String(), "response.completed") || first != 1 {
			t.Fatal("terminal escaped verification", step)
		}
		if e := f.finish(); e != nil || !bytes.Equal(w.Body.Bytes(), eventFixture) {
			t.Fatal("SSE not byte-exact", step)
		}
	}
}
func TestSystemLibZstdDictionaryInterop(t *testing.T) {
	bin, e := exec.LookPath("zstd")
	if e != nil {
		t.Skip("zstd CLI unavailable")
	}
	dict := dictionary(bytes.Repeat([]byte("fixture identical delta alpha beta new"), 2200))
	real := append([]byte{}, dict[len(dict)-12000:]...)
	real = append(real, []byte("tail")...)
	p := filepath.Join(t.TempDir(), "dict")
	os.WriteFile(p, dict, 0600)
	cmd := exec.Command(bin, "-q", "--check", "-D", p, "-c")
	cmd.Stdin = bytes.NewReader(real)
	coded, e := cmd.Output()
	if e != nil {
		t.Fatal(e)
	}
	fr := newFrameReader(bytes.NewReader(coded))
	d, e := zstd.NewReader(fr, zstd.WithDecoderDictRaw(0, dict), zstd.WithDecoderConcurrency(1))
	if e != nil {
		t.Fatal(e)
	}
	b, e := io.ReadAll(d)
	d.Close()
	if e != nil || fr.verify() != nil || !bytes.Equal(b, real) {
		t.Fatal("libzstd C -> Go dictionary failure", e)
	}
	enc, _ := zstd.NewWriter(nil, zstd.WithEncoderCRC(true))
	req := enc.EncodeAll(real, nil)
	enc.Close()
	cmd = exec.Command(bin, "-q", "-d", "-c")
	cmd.Stdin = bytes.NewReader(req)
	b, e = cmd.Output()
	if e != nil || !bytes.Equal(b, real) {
		t.Fatal("Go -> libzstd C failure", e)
	}
}
func TestSafePathAndNoReplayOnModelError(t *testing.T) {
	calls := 0
	r, _ := relayTest(t, func(w http.ResponseWriter, q *http.Request) { calls++; w.WriteHeader(401) })
	for _, p := range []string{"/v1/compress", "/v1/compress//foo", "/v1/compress/%2e%2e/admin", "/v1/compress/../", "/admin"} {
		w, _ := sendLocal(r, "GET", p, nil, nil)
		if w.Code != 403 {
			t.Fatal(w.Code)
		}
	}
	for _, m := range []string{"GET", "POST"} {
		w, _ := sendLocal(r, m, "/v1/compress/models", nil, map[string]string{"Origin": "https://example.invalid"})
		if w.Code != 403 {
			t.Fatal("cross-origin not rejected")
		}
	}
	w, _ := sendLocal(r, "GET", "/v1/compress/models", nil, nil)
	if w.Code != 401 || calls != 1 {
		t.Fatal("unexpected calls", calls)
	}
}
func TestLoadAndSecretSeparation(t *testing.T) {
	received := make(chan struct{})
	stream := make(chan struct{})
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	r, s := relayTest(t, func(w http.ResponseWriter, q *http.Request) {
		if q.Method == "HEAD" {
			if q.Header.Get("X-Relay-Key") != fixtureKey {
				w.WriteHeader(401)
				return
			}
			if q.Header.Get("X-Relay-Probe") != "GET" || q.Header.Get("Authorization") != "" || q.Header.Get("X-Relay-Id") != digest(nil) {
				t.Error("bad model-free probe")
			}
			w.Header().Set("X-Relay-Codec", codec)
			w.Header().Set("X-Relay-Hit", "0")
			w.WriteHeader(204)
			return
		}
		close(received)
		<-stream
		setOut(w, "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-release
		w.Write(zipped(t, eventFixture, nil))
	})
	c, _ := r.snapshot()
	if r.probe(context.Background(), c) != "reachable" {
		t.Fatal("probe")
	}
	c.Key = strings.Repeat("x", 32)
	if r.probe(context.Background(), c) != "pair_auth_failed" {
		t.Fatal("bad key misclassified")
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); sendLocal(r, "GET", "/v1/compress/responses", nil, nil) }()
	<-received
	if s := r.stats.view(1, "i"); s.Waiting != 1 || s.Streaming != 0 {
		t.Fatalf("wrong waiting %v", s)
	}
	c.Revision = 2
	if e := r.configure(c); e != nil {
		t.Fatal(e)
	}
	close(stream)
	until := time.Now().Add(2 * time.Second)
	for r.stats.view(1, "i").Streaming == 0 && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	if v := r.stats.view(2, "i"); v.Streaming != 1 || v.Waiting != 0 {
		t.Fatalf("wrong streaming %v", v)
	}
	close(release)
	wg.Wait()
	b, _ := json.Marshal(r.stats.view(2, "i"))
	if bytes.Contains(b, []byte(fixtureKey)) || bytes.Contains(b, []byte("hello")) || bytes.Contains(b, []byte("model-fixture")) {
		t.Fatal("sensitive data in stats")
	}
	s.Close()
	if r.probe(context.Background(), c) != "offline" {
		t.Fatal("offline misclassified")
	}
}
func TestNativeCodexProfile(t *testing.T) {
	bin := os.Getenv("ORCA_CODEX_CLI")
	if bin == "" {
		t.Skip("set ORCA_CODEX_CLI to a local Codex executable")
	}
	var got atomic.Int32
	var cut atomic.Bool
	const word = "ORCA_FIXTURE_OK"
	r, rs := relayTest(t, func(w http.ResponseWriter, q *http.Request) {
		if q.Method == "HEAD" && q.URL.Path == "/v1/compress/models" && q.Header.Get("X-Relay-Key") == fixtureKey && q.Header.Get("Authorization") == "" {
			w.Header().Set("X-Relay-Codec", codec)
			w.Header().Set("X-Relay-Hit", "0")
			w.WriteHeader(204)
			return
		}
		if q.URL.Path != "/v1/compress/responses" || q.Header.Get("Authorization") != "Bearer only-model-key" || q.Header.Get("X-Relay-Key") != fixtureKey {
			http.Error(w, "bad fixture request", 400)
			return
		}
		b, _ := io.ReadAll(q.Body)
		p := plainFrame(t, b)
		var payload struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(p, &payload) != nil || payload.Model != "fixture" {
			t.Errorf("expected inherited configured model, received %q", payload.Model)
		}
		if q.Header.Get("X-Relay-Id") != digest(p) {
			t.Error("digest")
		}
		got.Add(1)
		setOut(w, "text/event-stream")
		var out bytes.Buffer
		add := func(event string, x any) {
			b, _ := json.Marshal(x)
			fmt.Fprintf(&out, "event: %s\ndata: %s\n\n", event, b)
		}
		item := map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": word, "annotations": []any{}}}}
		add("response.created", map[string]any{"type": "response.created", "response": map[string]any{"id": "resp_1", "status": "in_progress", "output": []any{}}})
		add("response.output_item.added", map[string]any{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "content": []any{}}})
		add("response.output_text.delta", map[string]any{"type": "response.output_text.delta", "item_id": "msg_1", "output_index": 0, "content_index": 0, "delta": word})
		add("response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item})
		add("response.completed", map[string]any{"type": "response.completed", "response": map[string]any{"id": "resp_1", "status": "completed", "output": []any{item}, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2}}})
		frame := zipped(t, out.Bytes(), dictionary(p))
		if cut.Load() {
			frame = frame[:len(frame)-2]
		}
		w.Write(frame)
	})
	home := t.TempDir()
	if peer := os.Getenv("ORCA_TEST_HEADLESS_PEER"); peer != "" {
		ca := filepath.Join(t.TempDir(), "loopback-ca.pem")
		if e := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rs.Certificate().Raw}), 0600); e != nil {
			t.Fatal(e)
		}
		lifecycle, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		child := exec.CommandContext(lifecycle, peer, "run", "--remote", rs.URL, "--key-stdin", "--model-env", "ORCA_FIXTURE_MODEL")
		child.Env = []string{"CODEX_HOME=" + home, "HOME=" + home, "SSL_CERT_FILE=" + ca, "NO_PROXY=*"}
		child.Stdin = strings.NewReader(fixtureKey + "\n")
		pipe, e := child.StderrPipe()
		if e != nil {
			t.Fatal(e)
		}
		if e = child.Start(); e != nil {
			t.Fatal(e)
		}
		defer func() { cancel(); _ = child.Wait() }()
		line, e := bufio.NewReader(pipe).ReadString('\n')
		if e != nil || !strings.HasPrefix(line, "Ready on http://"+localAddr+"/") {
			t.Fatal("actual headless peer did not report ready")
		}
	} else {
		l, e := net.Listen("tcp4", localAddr)
		if e != nil {
			t.Fatal("dedicated fixture port unavailable")
		}
		srv := &http.Server{Handler: r}
		go srv.Serve(l)
		defer srv.Close()
		if e := cliProfile(home, "ORCA_FIXTURE_MODEL"); e != nil {
			t.Fatal(e)
		}
	}
	if e := os.WriteFile(filepath.Join(home, "config.toml"), []byte("model = \"fixture\"\n"), 0600); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 22*time.Second)
	defer cancel()
	out := filepath.Join(home, "answer")
	args := []string{"exec", "--ephemeral", "--skip-git-repo-check", "--profile", "codex-relay", "--output-last-message", out}
	if os.Getenv("ORCA_TEST_LOOPBACK_NAMESPACE") == "1" {
		dev, e := os.ReadFile("/proc/net/dev")
		names := []string{}
		for _, line := range strings.Split(string(dev), "\n") {
			if name, _, ok := strings.Cut(line, ":"); ok {
				names = append(names, strings.TrimSpace(name))
			}
		}
		if e != nil || len(names) != 1 || names[0] != "lo" {
			t.Fatal("requires a namespace with only loopback")
		}
		args = append(args, "--sandbox", "workspace-write", "-c", "sandbox_workspace_write.network_access=true")
	}
	args = append(args, "Reply once without using tools.")
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "CODEX_HOME=" + home, "PATH=" + os.Getenv("PATH"), "ORCA_FIXTURE_MODEL=only-model-key", "NO_PROXY=localhost,127.0.0.1", "HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1", "DISABLE_TELEMETRY=1"}
	log, e := cmd.CombinedOutput()
	ans, _ := os.ReadFile(out)
	if e != nil || strings.TrimSpace(string(ans)) != word || got.Load() != 1 {
		t.Fatalf("codex=%v fixture-calls=%d output=%s", e, got.Load(), strings.ReplaceAll(string(log), "only-model-key", "[fixture]"))
	}
	sum := sha256.Sum256(ans)
	t.Logf("stock Codex: one HTTPS fixture request via local relay; final output digest %x", sum)
	if os.Getenv("ORCA_TEST_HEADLESS_PEER") != "" && os.Getenv("ORCA_TEST_LOOPBACK_NAMESPACE") == "1" {
		cut.Store(true)
		badArgs := append([]string(nil), args[:len(args)-1]...)
		for i, v := range badArgs {
			if v == out {
				badArgs[i] = out + "-interrupted"
			}
		}
		badArgs = append(badArgs, "--json", "-c", "model_providers.codex_relay_edge.stream_max_retries=0", "-c", "model_providers.codex_relay_edge.request_max_retries=0", "Reply once without using tools.")
		interrupted := exec.CommandContext(ctx, bin, badArgs...)
		interrupted.Dir = home
		interrupted.Env = cmd.Env
		detail, err := interrupted.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || ctx.Err() != nil || got.Load() < 2 || bytes.Contains(detail, []byte(`"type":"turn.completed"`)) || !bytes.Contains(detail, []byte(`"type":"turn.failed"`)) {
			t.Fatalf("stock Codex cut rejection: err=%v calls=%d output=%s", err, got.Load(), strings.ReplaceAll(string(detail), "only-model-key", "[fixture]"))
		}
		t.Logf("stock Codex rejected the damaged zstd frame: exit %d and turn.failed; no turn.completed", exit.ExitCode())
	}
}

func TestOversizeDownloadRespectsReceiverCache(t *testing.T) {
	w := httptest.NewRecorder()
	f := &flowWriter{dst: w, remember: true}
	if n, e := f.Write(make([]byte, window)); n != window || e != nil || !f.remember {
		t.Fatal("exact boundary")
	}
	if _, e := f.Write([]byte("x")); e != nil || f.remember || len(f.last) > 0 {
		t.Fatal("oversize response must not offer a dictionary the host discarded")
	}
}
