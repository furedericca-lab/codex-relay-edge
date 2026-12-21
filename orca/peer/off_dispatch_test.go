package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Only the control endpoint below uses the exact-name synthetic fixture CA.
// The model endpoint is an ordinary independent local TLS receiver; no real
// request, credential, network proxy or desktop vault participates.
func TestVerifiedOffDispatchChecksCurrentAuthority(t *testing.T) {
	for _, direct := range []bool{false, true} {
		name := "compressed"
		if direct {
			name = "direct"
		}
		t.Run(name, func(t *testing.T) {
			cert, key, roots := testCA(t, []string{testOrigin})
			leaf, e := tls.LoadX509KeyPair(cert, key)
			if e != nil {
				t.Fatal(e)
			}
			type scenario struct {
				mode, response string
				start          chan struct{}
				continueGET    chan struct{}
			}
			var current atomic.Pointer[scenario]
			current.Store(&scenario{mode: "off"})
			var queries, outbound atomic.Int64
			var miss atomic.Bool
			control := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
				if q.Method != "GET" || q.URL.Path != pairPolicy || q.Header.Get("Authorization") != "" || q.Header.Get("X-Relay-Key") != "" || q.ContentLength != 0 {
					t.Error("policy check must contain no model or credential material")
					w.WriteHeader(400)
					return
				}
				queries.Add(1)
				x := current.Load()
				if x.start != nil {
					close(x.start)
					select {
					case <-x.continueGET:
						x = current.Load()
					case <-q.Context().Done():
						return
					}
				}
				switch x.response {
				case "timeout":
					<-q.Context().Done()
					return
				case "unavailable":
					w.WriteHeader(503)
					return
				case "redirect":
					http.Redirect(w, q, "https://not-the-origin.invalid/", 302)
					return
				case "duplicate-header":
					w.Header().Add("Content-Type", "application/json")
				}
				w.Header().Add("Content-Type", "application/json")
				w.Header().Set("Cache-Control", "no-store, no-transform")
				_ = json.NewEncoder(w).Encode(policyReply{Version: 1, Endpoint: testRemote, Mode: x.mode})
			}))
			control.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}}
			control.StartTLS()
			defer control.Close()
			data := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
				outbound.Add(1)
				want := "/v1/compress/responses"
				if direct {
					want = "/v1/responses"
				}
				if q.URL.Path != want {
					t.Errorf("verified Off path = %s; want %s", q.URL.Path, want)
				}
				if miss.Swap(false) {
					if q.Header.Get("X-Relay-Prefix") == "" {
						t.Error("fixture did not offer a cache prefix")
					}
					// This is the documented pre-model cache miss. The trusted
					// policy changes before any replay could be dispatched.
					current.Store(&scenario{mode: "standard"})
					w.Header().Set("X-Relay-Codec", codec)
					w.Header().Set("X-Relay-Hit", "0")
					w.WriteHeader(409)
					return
				}
				w.WriteHeader(204)
			}))
			defer data.Close()
			tr := data.Client().Transport.(*http.Transport).Clone()
			tr.DialContext = dialAddr(data.Listener.Addr().String(), nil)
			tr.TLSClientConfig = tr.TLSClientConfig.Clone()
			tr.TLSClientConfig.ServerName = "example.com"
			defer tr.CloseIdleConnections()
			cfg := Config{Remote: testRemote, Key: fixtureBearer, Revision: 1}
			r := testGateway(t, t.TempDir(), cfg, &http.Client{Transport: tr}, originHTTP{roots: roots, dial: dialAddr(control.Listener.Addr().String(), nil), pool: &originPool{}}, &testVault{})
			defer r.encoder.Close()
			r.gateway.direct.Store(direct)
			a := r.gateway.enroll
			seedVerifiedOff := func() {
				t.Helper()
				current.Store(&scenario{mode: "off"})
				expire(a)
				if why := a.update(context.Background(), cfg, false); why != "" {
					t.Fatal(why)
				}
				if p, _ := a.display(cfg); p != "off" {
					t.Fatal("failed to seed a fresh cached Off observation", p)
				}
			}
			request := func(ctx context.Context, body io.Reader) *http.Request {
				q := httptest.NewRequestWithContext(ctx, "POST", "/v1/compress/responses", body)
				q.Host = localAddr
				q.Header.Set("Authorization", "Bearer fixture-model-not-for-control")
				q.Header.Set("Content-Type", "application/json")
				return q
			}
			send := func(ctx context.Context, body io.Reader) *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				r.ServeHTTP(w, request(ctx, body))
				return w
			}
			body := func() io.Reader { return strings.NewReader(`{"model":"test","input":"only data authority gets this"}`) }
			seedVerifiedOff()
			q0 := queries.Load()
			if w := send(context.Background(), body()); w.Code != 204 || queries.Load() != q0+1 || outbound.Load() != 1 {
				t.Fatal("a fresh verified-Off dispatch did not reach the expected path", w.Code)
			}
			for _, c := range []struct{ mode, response, code string }{
				{"standard", "", "PAIR_ENABLE_REQUIRED"},
				{"forward-secret", "", "PAIR_ENABLE_REQUIRED"},
				{"off", "unavailable", "PAIR_ORIGIN_UNVERIFIED"},
				{"off", "redirect", "PAIR_ORIGIN_UNVERIFIED"},
				{"off", "duplicate-header", "PAIR_ORIGIN_UNVERIFIED"},
				{"off", "timeout", "PAIR_ORIGIN_UNVERIFIED"},
			} {
				seedVerifiedOff()
				current.Store(&scenario{mode: c.mode, response: c.response})
				ctx := context.Background()
				cancel := func() {}
				if c.response == "timeout" {
					ctx, cancel = context.WithTimeout(ctx, 250*time.Millisecond)
				}
				w := send(ctx, body())
				cancel()
				if w.Code != 428 || !strings.Contains(w.Body.String(), c.code) || outbound.Load() != 1 {
					t.Fatalf("current policy %s/%s: %d %s, outbound=%d", c.mode, c.response, w.Code, w.Body, outbound.Load())
				}
			}
			seedVerifiedOff()
			paused := &scenario{mode: "off", start: make(chan struct{}), continueGET: make(chan struct{})}
			current.Store(paused)
			finished := make(chan *httptest.ResponseRecorder, 1)
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			go func() { finished <- send(ctx, body()) }()
			select {
			case <-paused.start:
			case <-ctx.Done():
				t.Fatal("request never asked the current trusted authority")
			}
			current.Store(&scenario{mode: "standard"})
			close(paused.continueGET)
			w := <-finished
			if w.Code != 428 || !strings.Contains(w.Body.String(), "PAIR_ENABLE_REQUIRED") || outbound.Load() != 1 {
				t.Fatal("used stale Off while waiting on the current authority", w.Code, w.Body, outbound.Load())
			}
			if !direct {
				seedVerifiedOff()
				prefix := bytes.Repeat([]byte("existing fixture material "), 900)
				plain := append(bytes.Clone(prefix), []byte(" new tail")...)
				q := request(context.Background(), bytes.NewReader(plain))
				r.hist.put(scope(q.Header, q.Method, q.URL.RequestURI()), "up", prefix)
				miss.Store(true)
				w := httptest.NewRecorder()
				r.ServeHTTP(w, q)
				if w.Code != 428 || !strings.Contains(w.Body.String(), "PAIR_ENABLE_REQUIRED") || outbound.Load() != 2 {
					t.Fatal("an authorized cache miss replay used old transport policy", w.Code, w.Body, outbound.Load())
				}
			}
		})
	}
}
