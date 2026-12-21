package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Real peer code, stock RS and TLS terminator. Replace only the OS vault at the
// type boundary in tests on executors that disallow AF_UNIX. A second OS process
// reopens the same synthetic vault. No test paths are reachable in the release.
type fixtureSharedVault struct{ dir string }

func (v fixtureSharedVault) get(k string) (string, error) {
	b, e := os.ReadFile(filepath.Join(v.dir, "fixture-vault-"+digest([]byte(k))))
	return string(b), e
}
func (v fixtureSharedVault) put(k, value string) error {
	return os.WriteFile(filepath.Join(v.dir, "fixture-vault-"+digest([]byte(k))), []byte(value), 0600)
}
func TestStockSameAuthority(t *testing.T) {
	if os.Getenv("ORCA_SYNTHETIC_SAME_AUTHORITY") != "1" || os.Getenv("RELAY_TEST_KEYRING_DISPOSABLE") != "1" {
		t.Skip("run from the isolated stock same-authority matrix")
	}
	var f struct{ Remote, Key, Model, Expected, Dir, Phase, Legacy string }
	if json.NewDecoder(io.LimitReader(os.Stdin, 65536)).Decode(&f) != nil {
		t.Fatal("invalid synthetic input")
	}
	u, e := url.Parse(f.Remote)
	if e != nil || u.Scheme != "https" || u.Hostname() != "127.0.0.1" || u.Path != "/v1/compress" {
		t.Fatal("fixture must use one loopback HTTPS authority")
	}

	var vault enrollmentVault = osEnrollmentVault{}
	if os.Getenv("RELAY_TEST_SHARED_VAULT_STUB") == "1" {
		vault = fixtureSharedVault{f.Dir}
	}
	r, e := loadGatewayWithVault(f.Dir, f.Remote, vault)
	if e != nil {
		t.Fatal("gateway or isolated system vault unavailable")
	}
	defer r.client.CloseIdleConnections()
	g := r.gateway
	update := func(op, key string) Answer {
		return g.update(r, "test-instance", Command{Op: op, Config: Config{Remote: f.Remote, Key: key}})
	}
	dispatch := func() (int, []byte) {
		q := httptest.NewRequest(http.MethodPost, "/v1/compress/responses", strings.NewReader(`{"model":"gpt-5","input":"isolated stock RS compatibility test","stream":true}`))
		q.Host = localAddr
		q.Header.Set("Authorization", f.Model)
		q.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		r.ServeHTTP(out, q)
		return out.Code, out.Body.Bytes()
	}
	c, _ := r.snapshot()
	if f.Phase == "unprovisioned" {
		if a := update("save_connection", f.Key); a.OK || a.Code != "pair_shared_unverified" {
			t.Fatal("unprovisioned pairing was accepted", a.Code)
		}
		if after, _ := r.snapshot(); after != c {
			t.Fatal("failed enrollment overwrote the current connection")
		}
		return
	}
	if f.Phase == "first" {
		var wrong [64]byte
		if _, e = rand.Read(wrong[:]); e != nil {
			t.Fatal("test random failed")
		}
		if a := update("save_connection", sharedPrefix+base64.RawURLEncoding.EncodeToString(wrong[:])); a.OK || a.Code != "pair_shared_unverified" {
			t.Fatal("wrong credential was accepted", a.Code)
		}
		if a := update("save_connection", f.Key); !a.OK {
			t.Fatal("valid credential save failed", a.Code)
		}
		if s, _ := dispatch(); s != 428 {
			t.Fatal("protected mode released a request before first approval", s)
		}
		if a := update("enable_encryption", ""); !a.OK || a.State.PairPolicy != "standard" {
			t.Fatal("first click did not verify Standard", a.Code)
		}
		c, _ = r.snapshot()
		_, policy, problem := g.enroll.effective(context.Background(), c)
		if policy != "standard" || problem != "" {
			t.Fatal("Standard key not available after pairing")
		}
		g.enroll.mu.Lock()
		pub := g.enroll.state.Medium
		g.enroll.mu.Unlock()
		historical := Config{Remote: f.Remote, Key: f.Legacy + "~" + pub, Revision: 1}
		old, e := newRelay(historical, r.client)
		if e != nil {
			t.Fatal("legacy negative fixture failed to construct")
		}
		if s := old.probe(context.Background(), historical); s == "reachable" {
			t.Fatal("old HTTP bearer authorized a shared-only Standard request")
		}
	} else if c.Key != f.Key {
		t.Fatal("new process did not restore the credential from the system vault")
	}
	saved, e := g.read("config.json")
	if e != nil || strings.Contains(saved, sharedPrefix) || !strings.Contains(saved, sharedVaultRef) {
		t.Fatal("new credential is not isolated in the vault")
	}
	if f.Phase == "invalid-edge" {
		if s, _ := dispatch(); s != 428 {
			t.Fatal("invalid same-URL control caused plaintext fallback", s)
		}
		if p := r.probe(context.Background(), c); p != "pair_shared_unverified" {
			t.Fatal("bogus same-host policy appeared verified", p)
		}
		return
	}
	req, body := dispatch()
	expected, e := base64.StdEncoding.DecodeString(f.Expected)
	if e != nil || req != 200 || string(body) != string(expected) {
		t.Fatal("RS response did not restore exact SSE", req, len(body), len(expected))
	}
	p := f.Phase
	if p == "first" {
		p = "standard"
	}
	if s, _ := r.gateway.enroll.display(c); f.Phase != "first" && s != p {
		t.Fatal("mode after restart was not authenticated", s)
	}
	t.Logf("%s: exact %d-byte SSE, verified using a saved one-field credential", p, len(body))
}

func TestTrustedRelayBootstrap(t *testing.T) {
	pkg := os.Getenv("RELAY_TEST_PACKAGE")
	if pkg == "" {
		t.Skip("set RELAY_TEST_PACKAGE to an RS plugin archive")
	}
	for _, mode := range []string{"standard", "forward-secret", "off"} {
		t.Run(mode, func(t *testing.T) {
			state := t.TempDir()
			if os.Chmod(state, 0700) != nil {
				t.Fatal("private server state")
			}
			var active atomic.Pointer[livePlugin]
			active.Store(startConfiguredFixture(t, pkg, mode, "", true, map[string]any{"trust-relay-key": true, "fixtureState": state}))
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				body, _ := io.ReadAll(req.Body)
				if req.Header.Get("X-Relay-Key") != "" || req.Header.Get("Authorization") != "" || strings.Contains(string(body), fixtureBearer) || !strings.HasPrefix(req.URL.Path, "/v1/compress/.inner/") {
					t.Error("unexpected ordinary request or exposed credential")
					w.WriteHeader(400)
					return
				}
				v, err := active.Load().call(fixtureRequest{Method: req.Method, Path: req.URL.RequestURI(), Headers: req.Header, Body: body})
				if err != nil || v.ModelCalls != 0 || strings.Contains(string(v.Body), sharedPrefix) {
					t.Error("unexpected model call or plaintext response")
					w.WriteHeader(500)
					return
				}
				for k, vals := range v.Headers {
					for _, val := range vals {
						w.Header().Add(k, val)
					}
				}
				w.WriteHeader(v.Status)
				w.Write(v.Body)
			}))
			defer srv.Close()
			dir := t.TempDir()
			if os.Chmod(dir, 0700) != nil {
				t.Fatal("private dir")
			}
			remote := srv.URL + "/v1/compress"
			vault := fixtureSharedVault{dir}
			r, err := loadGatewayWithVault(dir, remote, vault)
			if err != nil {
				t.Fatal(err)
			}
			g := r.gateway
			r.client = srv.Client()
			g.enroll.sharedClient = r.client
			pair := func(k string) Answer {
				return g.update(r, "test", Command{Op: "pair_connection", Config: Config{Remote: remote, Key: k}})
			}
			if pair(fixtureBearer + "x").OK {
				t.Fatal("wrong relay key accepted")
			}
			var a Answer
			if mode == "standard" {
				c := Config{Key: fixtureBearer, Remote: remote, Revision: 2}
				if err := g.saveConnection(c); err != nil || r.configure(c) != nil {
					t.Fatal("cannot set up saved key")
				}
				a = g.update(r, "test", Command{Op: "pair_connection"})
			} else {
				a = pair(fixtureBearer)
			}
			if mode == "off" {
				if a.OK || a.Code != "pair_bootstrap_failed" {
					t.Fatal("paired while off")
				}
				return
			}
			if !a.OK || a.State.PairPolicy != mode || a.State.PairNeedsEnable {
				t.Fatal("pairing failed", a.Code)
			}
			c, err := g.loadConnection("")
			file, _ := g.read("config.json")
			if err != nil || !isShared(c.Key) || strings.Contains(file, sharedPrefix) || strings.Contains(file, fixtureBearer) {
				t.Fatal("missing private vault binding")
			}
			if pair(fixtureBearer + "x").OK {
				t.Fatal("bad rotation succeeded")
			}
			if after, _ := r.snapshot(); after.Key != c.Key {
				t.Fatal("failed rotation changed active connection")
			}
			active.Load().stop()
			active.Store(startConfiguredFixture(t, pkg, mode, "", true, map[string]any{"fixtureState": state}))
			if a := pair(fixtureBearer); a.OK || a.Code != "pair_bootstrap_failed" {
				t.Fatal("bootstrap remained open after opt-out")
			}
			policy, err := sharedPolicy(context.Background(), r.client, c, true)
			if err != nil || policy.Mode != mode {
				t.Fatal("saved pairing lost on opt-out")
			}
		})
	}
}
