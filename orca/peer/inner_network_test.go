//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// This is a protocol-7 fixture, not a full RS deployment. It forwards a plugin
// frame to the TLS socket as soon as the plugin emits it, not after the stream.
func (f *livePlugin) pipe(q fixtureRequest, w http.ResponseWriter) error {
	f.Lock()
	defer f.Unlock()
	q.Early = true
	if e := json.NewEncoder(f.in).Encode(q); e != nil {
		return e
	}
	for {
		line, e := f.out.ReadBytes('\n')
		if e != nil {
			return e
		}
		var v struct {
			Head    bool
			Frame   *string
			Status  int
			Headers http.Header
		}
		if e = json.Unmarshal(line, &v); e != nil {
			return e
		}
		if v.Head {
			for k, hs := range v.Headers {
				for _, h := range hs {
					w.Header().Add(k, h)
				}
			}
			w.WriteHeader(v.Status)
			w.(http.Flusher).Flush()
			continue
		}
		if v.Frame != nil {
			b, e := base64.StdEncoding.DecodeString(*v.Frame)
			if e != nil {
				return e
			}
			_, _ = w.Write(b)
			w.(http.Flusher).Flush()
			continue
		}
		return nil
	}
}
func corpus() (req, out []byte) {
	var prompt, events bytes.Buffer
	for i := 0; i < 500; i++ {
		fmt.Fprintf(&prompt, " file%d.go contains tool fixture_%d = %d;", i%29, i%79, (i*117733)%14699)
	}
	data, _ := json.Marshal(map[string]any{"model": "fixture", "input": prompt.String(), "stream": true})
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&events, "event: response.output_text.delta\ndata: {\"delta\":\"synthetic response %d %d\"}\n\n", i, i*719)
	}
	events.WriteString("data: [DONE]\n\n")
	return data, events.Bytes()
}
func runOffer(r *Relay, req, want []byte, timeout time.Duration) (bool, float64, float64) {
	server := httptest.NewUnstartedServer(r)
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.Start()
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	q, _ := http.NewRequestWithContext(ctx, "POST", server.URL+"/v1/compress/responses", bytes.NewReader(req))
	q.Host = localAddr
	q.Header.Set("Content-Type", "application/json")
	q.Header.Set("Authorization", "Bearer synthetic-MODEL-secret")
	begin := time.Now()
	resp, e := server.Client().Do(q)
	if e != nil {
		return false, 0, 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return false, 0, 0
	}
	br := bufio.NewReader(resp.Body)
	var raw bytes.Buffer
	var first, last, maxgap float64
	for {
		l, e := br.ReadString('\n')
		raw.WriteString(l)
		if strings.HasPrefix(l, "data: {") {
			at := float64(time.Since(begin)) / float64(time.Millisecond)
			if first == 0 {
				first = at
			} else {
				maxgap = math.Max(maxgap, at-last)
			}
			last = at
		}
		if e != nil {
			return e == io.EOF && bytes.Equal(raw.Bytes(), want), first, maxgap
		}
	}
}

type linkMetrics struct{ UpBytes, DownBytes, UpRetransmits, DownRetransmits uint64 }
type offerResult struct {
	Seed               int
	First, Complete    bool
	Up, Down, RTX      uint64
	FirstTextMS, GapMS float64
}

func TestPacketImpairment(t *testing.T) {
	pkg, script, engine := os.Getenv("RELAY_TEST_PACKAGE"), os.Getenv("RELAY_WEAK_PY"), os.Getenv("RELAY_WEAK_ENGINE")
	if pkg == "" || script == "" || engine == "" {
		t.Skip("supply the optional unprivileged TCP packet engine and profile driver")
	}
	mode, profile := os.Getenv("RELAY_TIER"), os.Getenv("RELAY_PROFILE")
	if profile != "A" && profile != "B" && profile != "clean" {
		t.Fatal("profile must be clean/A/B")
	}
	if mode != "off" && mode != "standard" && mode != "forward-secret" {
		t.Fatal("tier")
	}
	rounds, _ := strconv.Atoi(os.Getenv("RELAY_ROUNDS"))
	if rounds <= 0 {
		rounds = 20
	}
	rtt, jitter, loss, corr, reorder := "0", "0", "0", "0", "0"
	if profile == "A" {
		rtt, jitter, loss = "200", "25", "0.30"
	} else if profile == "B" {
		rtt, jitter, loss, corr, reorder = "300", "200", "0.125", "0.60", "0.05"
	}
	req, response := corpus()
	for seed := 1; seed <= rounds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			f := startFixture(t, pkg, mode)
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				b, _ := io.ReadAll(req.Body)
				_ = f.pipe(fixtureRequest{Method: req.Method, Path: req.URL.RequestURI(), Headers: req.Header, Body: b, Response: response, Chunk: 220, PauseMS: 12}, w)
			}))
			srv.Config.ErrorLog = log.New(io.Discard, "", 0)
			srv.StartTLS()
			defer srv.Close()
			cmd := exec.Command("python3", script, "-target", srv.Listener.Addr().String(), "-rtt", rtt, "-jitter", jitter, "-loss", loss, "-seed", fmt.Sprint(seed))
			cmd.Env = append(os.Environ(), "WEAKNET_ENGINE="+engine, "WEAKNET_CORRELATION="+corr, "WEAKNET_REORDER="+reorder, "WEAKNET_MODE="+profile)
			stdout, _ := cmd.StdoutPipe()
			cmd.Stderr = os.Stderr
			if e := cmd.Start(); e != nil {
				t.Fatal(e)
			}
			once := false
			stop := func() linkMetrics {
				if once {
					return linkMetrics{}
				}
				once = true
				cmd.Process.Signal(syscall.SIGTERM)
				data, _ := io.ReadAll(stdout)
				e := cmd.Wait()
				var lm linkMetrics
				if e != nil || json.Unmarshal(bytes.TrimSpace(data), &lm) != nil {
					t.Errorf("packet counters unavailable: %v %s", e, data)
				}
				return lm
			}
			defer stop()
			buf := bufio.NewReader(stdout)
			addr, e := buf.ReadString('\n')
			if e != nil {
				t.Fatal(e)
			}
			addr = strings.TrimSpace(addr)
			transport := srv.Client().Transport.(*http.Transport).Clone()
			transport.DialContext = func(c context.Context, network, a string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(c, network, addr)
			}
			cl := &http.Client{Transport: transport}
			defer cl.CloseIdleConnections()
			key := f.key
			if mode == "off" {
				key = fixtureBearer
			}
			c := Config{srv.URL + "/v1/compress", key, 1}
			r, e := newRelay(c, cl)
			if e != nil {
				t.Fatal(e)
			}
			defer r.encoder.Close()
			z := offerResult{Seed: seed}
			for i := 0; i < 2; i++ {
				ok, first, gap := runOffer(r, req, response, 15*time.Second)
				if i == 0 {
					z.First = ok
				}
				if ok {
					z.Complete = true
					z.FirstTextMS = first
					z.GapMS = gap
					break
				}
			}
			cl.CloseIdleConnections()
			lm := stop()
			z.Up, z.Down, z.RTX = lm.UpBytes, lm.DownBytes, lm.UpRetransmits+lm.DownRetransmits
			js, _ := json.Marshal(z)
			t.Logf("OFFER %s %s %s", profile, mode, js)
		})
	}
}
