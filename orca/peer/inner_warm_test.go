//go:build linux

package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type measuredConn struct {
	net.Conn
	up, down *atomic.Uint64
}

func (c measuredConn) Read(b []byte) (int, error) {
	n, e := c.Conn.Read(b)
	c.up.Add(uint64(n))
	return n, e
}
func (c measuredConn) Write(b []byte) (int, error) {
	n, e := c.Conn.Write(b)
	c.down.Add(uint64(n))
	return n, e
}

type measuredListener struct {
	net.Listener
	up, down atomic.Uint64
}

func (l *measuredListener) Accept() (net.Conn, error) {
	c, e := l.Listener.Accept()
	if e != nil {
		return nil, e
	}
	return measuredConn{c, &l.up, &l.down}, nil
}

type measuredWriter struct {
	http.ResponseWriter
	down *atomic.Uint64
}

func (w measuredWriter) Write(b []byte) (int, error) {
	n, e := w.ResponseWriter.Write(b)
	w.down.Add(uint64(n))
	return n, e
}
func (w measuredWriter) Flush() { w.ResponseWriter.(http.Flusher).Flush() }
func readZipPeer(t *testing.T, archive string) string {
	t.Helper()
	f, e := zip.OpenReader(archive)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	pull := func(name string) []byte {
		h, e := f.Open("codex-relay-edge/" + name)
		if e != nil {
			t.Fatal(e)
		}
		defer h.Close()
		b, e := io.ReadAll(h)
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	var m struct{ SHA256, Target string }
	if json.Unmarshal(pull("bundle.json"), &m) != nil || m.Target != "linux-x64" {
		t.Fatal("wrong bundle")
	}
	b := pull("bin/codex-relay-peer")
	hash := sha256.Sum256(b)
	if hex.EncodeToString(hash[:]) != m.SHA256 {
		t.Fatal("peer digest")
	}
	p := filepath.Join(t.TempDir(), "peer")
	if e = os.WriteFile(p, b, 0700); e != nil {
		t.Fatal(e)
	}
	return p
}

// Wait for our child's Ready marker before touching even the loopback listener.
func launchZip(t *testing.T, bin, key string, srv *httptest.Server, expect bool) (*exec.Cmd, func()) {
	t.Helper()
	tmp := t.TempDir()
	ca := filepath.Join(tmp, "ca.crt")
	if e := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0600); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	cmd := exec.CommandContext(ctx, bin, "run", "--remote", srv.URL, "--key-stdin")
	cmd.Stdin = strings.NewReader(key + "\n")
	cmd.Env = []string{"HOME=" + tmp, "CODEX_HOME=" + tmp, "PATH=" + os.Getenv("PATH"), "SSL_CERT_FILE=" + ca, "NO_PROXY=*"}
	pipe, e := cmd.StderrPipe()
	if e != nil {
		cancel()
		t.Fatal(e)
	}
	if e = cmd.Start(); e != nil {
		cancel()
		t.Fatal(e)
	}
	ready := false
	var lines []string
	s := bufio.NewScanner(pipe)
	for s.Scan() {
		line := s.Text()
		lines = append(lines, line)
		if strings.Contains(line, "Ready on http://"+localAddr) {
			ready = true
			break
		}
	}
	if !ready || !expect {
		cancel()
		cmd.Wait()
		if expect != ready {
			t.Fatalf("expected ready=%t, got %v", expect, lines)
		}
		if !expect && !strings.Contains(strings.Join(lines, " "), "incompatible") && !strings.Contains(strings.Join(lines, " "), "failed") {
			t.Fatal("old peer failed for an unrelated reason", lines)
		}
		return nil, func() {}
	}
	go io.Copy(io.Discard, pipe)
	return cmd, func() { cancel(); cmd.Wait() }
}
func procTicks(pid int) (int64, error) {
	b, e := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if e != nil {
		return 0, e
	}
	i := strings.LastIndexByte(string(b), ')')
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 13 {
		return 0, io.ErrUnexpectedEOF
	}
	u, e := strconv.ParseInt(f[11], 10, 64)
	if e != nil {
		return 0, e
	}
	s, e := strconv.ParseInt(f[12], 10, 64)
	return u + s, e
}
func rustPID(t *testing.T, f *livePlugin) int {
	v, e := f.call(fixtureRequest{Stage: "fixture_pid"})
	if e != nil || v.PID <= 0 {
		t.Fatal("unavailable plugin PID")
	}
	return v.PID
}
func externalOffer(cl *http.Client, req, want []byte) (bool, float64, float64) {
	q, _ := http.NewRequest("POST", "http://"+localAddr+"/v1/compress/responses", bytes.NewReader(req))
	q.Header.Set("Authorization", "Bearer synthetic-MODEL-secret")
	q.Header.Set("Content-Type", "application/json")
	begin := time.Now()
	resp, e := cl.Do(q)
	if e != nil {
		return false, 0, 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return false, 0, 0
	}
	br := bufio.NewReader(resp.Body)
	var raw bytes.Buffer
	first, last, gap := 0., 0., 0.
	for {
		l, e := br.ReadString('\n')
		raw.WriteString(l)
		if strings.HasPrefix(l, "data: {") {
			now := float64(time.Since(begin)) / 1e6
			if first == 0 {
				first = now
			} else {
				gap = math.Max(gap, now-last)
			}
			last = now
		}
		if e != nil {
			return e == io.EOF && bytes.Equal(raw.Bytes(), want), first, gap
		}
	}
}

type warmStats struct {
	Mode                               string
	Block, Completed, Offered          int
	UpTLS, DownTLS, UpInner, DownInner uint64
	ClientTicks, RSTicks, First, Hello int64
	FirstMS, GapMS                     []float64
}

func TestWarmArtifactABBA(t *testing.T) {
	zipFile, pkg := os.Getenv("RELAY_ORCA_ZIP"), os.Getenv("RELAY_TEST_PACKAGE")
	if zipFile == "" || pkg == "" {
		t.Skip("set both verified candidate archives")
	}
	bin := readZipPeer(t, zipFile)
	req, resp := corpus()
	rounds, _ := strconv.Atoi(os.Getenv("RELAY_WARM_ROUNDS"))
	if rounds < 1 {
		rounds = 120
	}
	// Cold cases are recorded independently by TestPacketImpairment. Here bootstrap/probe/one warm-up precede counting.
	order := []string{"off", "standard", "forward-secret", "forward-secret", "standard", "off"}
	basePkg, baseZip := os.Getenv("RELAY_REFERENCE_RS"), os.Getenv("RELAY_REFERENCE_ORCA")
	if basePkg != "" && baseZip != "" {
		order = append([]string{"historical-off"}, append(order, "historical-off")...)
	}
	for block, mode := range order {
		t.Run(fmt.Sprint(block, "-", mode), func(t *testing.T) {
			source, exe, policy := pkg, bin, mode
			if mode == "historical-off" {
				source, exe, policy = basePkg, readZipPeer(t, baseZip), "legacy"
			}
			f := startFixture(t, source, policy)
			var up, down atomic.Uint64
			var first, hello atomic.Int64
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
				b, _ := io.ReadAll(q.Body)
				up.Add(uint64(len(b))) // authenticated application envelope bytes, header or body
				if raw := q.Header.Get("X-Cre-Frame"); raw != "" {
					f, e := base64.RawURLEncoding.DecodeString(raw)
					if e != nil {
						t.Error(e)
					}
					up.Add(uint64(len(f)))
				}

				if strings.HasSuffix(q.URL.Path, "/hello") {
					hello.Add(1)
				}
				if strings.HasSuffix(q.URL.Path, "/first") {
					first.Add(1)
				}
				_ = f.pipe(fixtureRequest{Method: q.Method, Path: q.URL.RequestURI(), Headers: q.Header, Body: b, Response: resp, Chunk: 620, PauseMS: 1}, measuredWriter{w, &down})
			}))
			l := &measuredListener{Listener: srv.Listener}
			srv.Listener = l
			srv.StartTLS()
			defer srv.Close()
			key := f.key
			if mode == "off" || mode == "historical-off" {
				key = fixtureBearer
			}
			if mode == "standard" {
				_, pin := binding(key)
				key = fixtureBearer + "~" + pin
			}
			peer, stop := launchZip(t, exe, key, srv, true)
			defer stop()
			cl := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 10 * time.Second}
			defer cl.CloseIdleConnections()
			if ok, _, _ := externalOffer(cl, req, resp); !ok {
				t.Fatal("warmup failed")
			}
			rsPid := rustPID(t, f)
			tick := func(pid int) int64 {
				x, e := procTicks(pid)
				if e != nil {
					t.Fatal(e)
				}
				return x
			}
			up0, down0, ub0, db0, c0, s0, h0, first0 := l.up.Load(), l.down.Load(), up.Load(), down.Load(), tick(peer.Process.Pid), tick(rsPid), hello.Load(), first.Load()
			z := warmStats{Mode: mode, Block: block, Offered: rounds}
			for range rounds {
				ok, firstMS, gap := externalOffer(cl, req, resp)
				if ok {
					z.Completed++
					z.FirstMS = append(z.FirstMS, firstMS)
					z.GapMS = append(z.GapMS, gap)
				}
			}
			z.UpTLS = l.up.Load() - up0
			z.DownTLS = l.down.Load() - down0
			z.UpInner = up.Load() - ub0
			z.DownInner = down.Load() - db0
			z.ClientTicks = tick(peer.Process.Pid) - c0
			z.RSTicks = tick(rsPid) - s0
			z.Hello = hello.Load() - h0
			z.First = first.Load() - first0
			b, _ := json.Marshal(z)
			t.Logf("WARM %s", b)
			if z.Completed != z.Offered {
				t.Fatal("completion mismatch")
			}
		})
	}
}

func TestPairedBinaries(t *testing.T) {
	n, o, p, h := os.Getenv("RELAY_ORCA_ZIP"), os.Getenv("RELAY_ORCA_OLD_ZIP"), os.Getenv("RELAY_TEST_PACKAGE"), os.Getenv("RELAY_TEST_OLD_PACKAGE")
	if n == "" || o == "" || p == "" || h == "" {
		t.Skip("supply all four installable release archives")
	}
	req, resp := corpus()
	for _, x := range []struct {
		mode, rs, peer string
		old, accept    bool
	}{{"legacy", h, o, true, true}, {"legacy", h, n, false, true}, {"off", p, o, true, true}, {"off", p, n, false, true}, {"standard", p, o, true, false}, {"standard", p, n, false, true}, {"forward-secret", p, o, true, false}, {"forward-secret", p, n, false, true}} {
		t.Run(fmt.Sprint(x.mode, "-old-client-", x.old), func(t *testing.T) {
			f := startFixture(t, x.rs, x.mode)
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
				b, _ := io.ReadAll(q.Body)
				_ = f.pipe(fixtureRequest{Method: q.Method, Path: q.URL.RequestURI(), Headers: q.Header, Body: b, Response: resp}, w)
			}))
			defer srv.Close()
			k := f.key
			if x.old || x.mode == "legacy" || x.mode == "off" {
				k = fixtureBearer
			} else if x.mode == "standard" {
				_, pin := binding(k)
				k = fixtureBearer + "~" + pin
			}
			_, stop := launchZip(t, readZipPeer(t, x.peer), k, srv, x.accept)
			defer stop()
			if x.accept {
				c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
				defer c.CloseIdleConnections()
				if ok, _, _ := externalOffer(c, req, resp); !ok {
					t.Fatal("model call failed")
				}
			}
		})
	}
}

func syntheticCases() map[string][2][]byte {
	img := image.NewRGBA(image.Rect(0, 0, 192, 192))
	rng := rand.New(rand.NewPCG(4, 8))
	for y := 0; y < 192; y++ {
		for x := 0; x < 192; x++ {
			val := rng.Uint64()
			img.SetRGBA(x, y, color.RGBA{uint8(val), uint8(val >> 8), uint8(val >> 16), 255})
		}
	}
	var pngData bytes.Buffer
	_ = png.Encode(&pngData, img)
	mk := func(prompt string, parts []string) [2][]byte {
		a, _ := json.Marshal(map[string]any{"model": "fixture", "input": prompt, "stream": true})
		var b bytes.Buffer
		for _, piece := range parts {
			x, _ := json.Marshal(map[string]string{"delta": piece})
			fmt.Fprintf(&b, "event: response.output_text.delta\r\ndata: %s\r\n\r\n", x)
		}
		b.WriteString("data: [DONE]\r\n\r\n")
		return [2][]byte{a, b.Bytes()}
	}
	large := make([]string, 700)
	for i := range large {
		large[i] = fmt.Sprintf("Synthetic turn %d: inventory.%d is %d and produces status %d. 你從這段能取出數字嗎？", i, i%37, i*i%17213, i%9)
	}
	code := make([]string, 250)
	for i := range code {
		code[i] = fmt.Sprintf("func check%d(ctx context.Context) error { return validate(ctx, %d) }", i, i*1789)
	}
	req, mixed := corpus()
	tools := []byte(": keepalive\n\nevent: response.function_call_arguments.delta\ndata: {\"delta\":\"{\\\"x\\\":1}\",\"item_id\":\"synthetic_call\"}\n\nevent: response.function_call_arguments.done\ndata: {\"arguments\":\"{\\\"x\\\":1}\"}\n\ndata: [DONE]\n\n")
	enc := base64.StdEncoding.EncodeToString(pngData.Bytes())
	return map[string][2][]byte{"short": mk("Hello?", []string{"Yes."}), "mixed": {req, mixed}, "long-session": mk(strings.Join(large, "\n"), large), "tool-calls": {req, tools}, "source-code": mk(strings.Join(code, "\n"), code), "PNG-heavy": mk("image/png;base64,"+enc, []string{enc})}
}
func TestSyntheticArtifacts(t *testing.T) {
	pkg := os.Getenv("RELAY_TEST_PACKAGE")
	if pkg == "" {
		t.Skip("supply RS archive")
	}
	cases := syntheticCases()
	for _, mode := range []string{"off", "standard", "forward-secret"} {
		t.Run(mode, func(t *testing.T) {
			f := startFixture(t, pkg, mode)
			var req, resp []byte
			var up, down atomic.Uint64
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
				b, _ := io.ReadAll(q.Body)
				up.Add(uint64(len(b))) // authenticated application envelope bytes, header or body
				if raw := q.Header.Get("X-Cre-Frame"); raw != "" {
					f, e := base64.RawURLEncoding.DecodeString(raw)
					if e != nil {
						t.Error(e)
					}
					up.Add(uint64(len(f)))
				}

				_ = f.pipe(fixtureRequest{Method: q.Method, Path: q.URL.RequestURI(), Headers: q.Header, Body: b, Response: resp}, measuredWriter{w, &down})
			}))
			l := &measuredListener{Listener: srv.Listener}
			srv.Listener = l
			srv.StartTLS()
			defer srv.Close()
			key := f.key
			if mode == "off" {
				key = fixtureBearer
			} else if mode == "standard" {
				_, pin := binding(key)
				key = fixtureBearer + "~" + pin
			}
			r, e := newRelay(Config{srv.URL + "/v1/compress", key, 1}, srv.Client())
			if e != nil {
				t.Fatal(e)
			}
			defer r.encoder.Close()
			for _, name := range []string{"short", "mixed", "tool-calls", "long-session", "source-code", "PNG-heavy"} {
				c := cases[name]
				req, resp = c[0], c[1]
				up0, down0, ub0, db0 := l.up.Load(), l.down.Load(), up.Load(), down.Load()
				w, cut := sendLocal(r, "POST", "/v1/compress/responses", req, map[string]string{"Authorization": "Bearer synthetic-MODEL-secret", "Content-Type": "application/json"})
				if cut || w.Code != 200 || !bytes.Equal(w.Body.Bytes(), resp) {
					t.Fatal("round-trip", name, w.Code)
				}
				b, _ := json.Marshal(map[string]any{"name": name, "mode": mode, "rawUp": len(req), "rawDown": len(resp), "TLSUp": l.up.Load() - up0, "TLSDown": l.down.Load() - down0, "bodyUp": up.Load() - ub0, "bodyDown": down.Load() - db0})
				t.Logf("CORPUS %s", b)
			}
		})
	}
}
