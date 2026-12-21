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
