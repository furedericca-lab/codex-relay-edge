//go:build linux

package main

// Test keys, CA and state are created afresh. No test trusts a machine-installed root.
import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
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

const testRemote = "https://synth.example.invalid/v1/compress"
const testOrigin = "relay-pair.synth.example.invalid"

type testVault struct {
	sync.Mutex
	m map[string]string
}

func (v *testVault) get(k string) (string, error) {
	v.Lock()
	defer v.Unlock()
	if v.m[k] == "" {
		return "", errVault
	}
	return v.m[k], nil
}
func (v *testVault) put(k, s string) error {
	v.Lock()
	defer v.Unlock()
	if v.m == nil {
		v.m = map[string]string{}
	}
	v.m[k] = s
	return nil
}
func port(t *testing.T) string {
	t.Helper()
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	s := l.Addr().String()
	l.Close()
	return s
}
func testCA(t *testing.T, hosts []string) (string, string, *x509.CertPool) {
	t.Helper()
	root, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Ephemeral fixture root"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	crt, e := x509.CreateCertificate(rand.Reader, template, template, &root.PublicKey, root)
	if e != nil {
		t.Fatal(e)
	}
	ca, _ := x509.ParseCertificate(crt)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: hosts, NotBefore: template.NotBefore, NotAfter: template.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	b, e := x509.CreateCertificate(rand.Reader, leaf, ca, &k.PublicKey, root)
	if e != nil {
		t.Fatal(e)
	}
	kb, _ := x509.MarshalPKCS8PrivateKey(k)
	dir := t.TempDir()
	cert := filepath.Join(dir, "leaf.pem")
	key := filepath.Join(dir, "key.pem")
	if os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: b}), 0600) != nil || os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), 0600) != nil {
		t.Fatal("fixture cert")
	}
	store := x509.NewCertPool()
	store.AddCert(ca)
	if os.WriteFile(cert+".ca", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: crt}), 0600) != nil {
		t.Fatal("CA")
	}
	return cert, key, store
}
func dialAddr(addr string, n *atomic.Int64) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		if n != nil {
			n.Add(1)
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}
}
func TestControlOriginBoundaries(t *testing.T) {
	for _, u := range []string{"http://example.com/v1/compress", "https://user@foo.invalid/v1/compress", "https://10.0.0.1/v1/compress", "https://host/v1/compress", "https://one.invalid/v1/compress?", "https://one.invalid/v1/compress/", "https://-bad.test/v1/compress"} {
		if _, e := controlOrigin(u); e == nil {
			t.Fatal("invalid control origin accepted", u)
		}
	}
	if s, e := controlOrigin(testRemote); e != nil || s != testOrigin {
		t.Fatal(s, e)
	}
	for _, names := range [][]string{{testOrigin}, {"*.synth.example.invalid"}, {testOrigin, "unrelated.invalid"}} {
		cert, key, roots := testCA(t, names)
		leaf, _ := tls.LoadX509KeyPair(cert, key)
		var get, post atomic.Int64
		var redirect, wrongEndpoint atomic.Bool
		h := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" {
				get.Add(1)
				if r.Header.Get("Authorization") != "" {
					t.Error("authentication sent with discovery")
				}
			} else {
				post.Add(1)
				if r.Header.Get("Authorization") != "Bearer "+fixtureBearer {
					t.Error("wrong credential")
				}
			}
			if redirect.Load() {
				http.Redirect(w, r, "https://other.invalid/", 302)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			endpoint := testRemote
			if wrongEndpoint.Load() {
				endpoint = "https://other.invalid/v1/compress"
			}
			_ = json.NewEncoder(w).Encode(policyReply{Version: 1, Mode: "off", Endpoint: endpoint})
		}))
		h.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}}
		h.StartTLS()
		defer h.Close()
		o := originHTTP{roots: roots, dial: dialAddr(h.Listener.Addr().String(), nil)}
		ctx := context.Background()
		r, pin, e := o.get(ctx, testRemote, "", "", false)
		if len(names) != 1 || names[0] != testOrigin {
			if e == nil || get.Load()+post.Load() != 0 {
				t.Fatal("wrong authority reached HTTP")
			}
			continue
		}
		if e != nil || r.Material != "" || get.Load() != 1 {
			t.Fatal("public discovery", e)
		}
		if _, _, e = o.get(ctx, testRemote, "invalid-pin", fixtureBearer, true); e == nil || post.Load() != 0 {
			t.Fatal("pin change released bearer")
		}
		if _, _, e = (originHTTP{dial: o.dial}).get(ctx, testRemote, "", fixtureBearer, true); e == nil || post.Load() != 0 {
			t.Fatal("untrusted locally minted CA released bearer")
		}
		redirect.Store(true)
		if _, _, e = o.get(ctx, testRemote, pin, fixtureBearer, true); e == nil {
			t.Fatal("redirect followed")
		}
		wrongEndpoint.Store(true)
		redirect.Store(false)
		if _, _, e = o.get(ctx, testRemote, pin, "", false); e == nil {
			t.Fatal("wrong endpoint accepted")
		}
	}
}
func TestControlResumptionStillChecksPinnedOrigin(t *testing.T) {
	cert, key, roots := testCA(t, []string{testOrigin})
	leaf, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	var requests, resumed atomic.Int64
	h := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests.Add(1)
		if req.TLS.DidResume {
			resumed.Add(1)
		}
		if req.Method != "GET" || req.Header.Get("Authorization") != "" {
			t.Error("control must not release the bearer before pin verification")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(policyReply{Version: 1, Mode: "off", Endpoint: testRemote})
	}))
	h.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}}
	h.StartTLS()
	defer h.Close()
	origin := originHTTP{roots: roots, dial: dialAddr(h.Listener.Addr().String(), nil), sessions: tls.NewLRUClientSessionCache(8)}
	ctx := context.Background()
	_, pin, err := origin.get(ctx, testRemote, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, _, err = origin.get(ctx, testRemote, pin, "", false); err != nil {
			t.Fatal(err)
		}
	}
	if requests.Load() != 3 || resumed.Load() == 0 {
		t.Fatal("a TLS resume must still query current authority", requests.Load(), resumed.Load())
	}
	otherPin := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	if _, _, err := origin.get(ctx, testRemote, otherPin, fixtureBearer, true); err == nil || requests.Load() != 3 {
		t.Fatal("pin mismatch was permitted after TLS resumption")
	}
}

func TestPinnedControlReuseStillMakesFreshQueries(t *testing.T) {
	cert, key, roots := testCA(t, []string{testOrigin})
	leaf, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	var get, post, dials atomic.Int64
	var selected atomic.Value
	selected.Store("off")
	var cacheFault atomic.Bool
	h := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == "GET" {
			get.Add(1)
			if req.Header.Get("Authorization") != "" || req.ContentLength != 0 || req.Header.Get("Cache-Control") != "no-cache, no-store" {
				t.Error("fresh policy lookup carried data or lacked a no-cache request")
			}
		} else if req.Method == "POST" {
			post.Add(1)
			if req.Header.Get("Authorization") != "Bearer "+fixtureBearer {
				t.Error("unexpected enrollment request")
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store, no-transform")
		if cacheFault.Load() {
			w.Header().Set("Age", "1")
		}
		_ = json.NewEncoder(w).Encode(policyReply{Version: 1, Mode: selected.Load().(string), Endpoint: testRemote})
	}))
	h.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}}
	h.StartTLS()
	defer h.Close()
	o := originHTTP{roots: roots, dial: dialAddr(h.Listener.Addr().String(), &dials), sessions: tls.NewLRUClientSessionCache(8), pool: &originPool{}}
	ctx := context.Background()
	_, pin, err := o.get(ctx, testRemote, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if before, _, err := o.get(ctx, testRemote, pin, "", false); err != nil || before.Mode != "off" {
		t.Fatal("pinned Off test setup", err)
	}
	selected.Store("standard")
	if after, _, err := o.get(ctx, testRemote, pin, "", false); err != nil || after.Mode != "standard" || get.Load() != 3 || dials.Load() != 2 {
		t.Fatal("reused connection did not make a fresh policy query", err, get.Load(), dials.Load())
	}
	cacheFault.Store(true)
	if _, _, err := o.get(ctx, testRemote, pin, "", false); err == nil {
		t.Fatal("accepted stale authority response")
	}
	cacheFault.Store(false)
	selected.Store("off")
	if _, _, err := o.get(ctx, testRemote, pin, "", false); err != nil || dials.Load() != 3 {
		t.Fatal("did not discard transport after invalid policy", err, dials.Load())
	}
	if _, _, err := o.get(ctx, testRemote, pin, fixtureBearer, true); err != nil || post.Load() != 1 || dials.Load() != 4 {
		t.Fatal("credential POST reused the public pool", err, post.Load(), dials.Load())
	}
	otherPin := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	if _, _, err := o.get(ctx, testRemote, otherPin, "", false); err == nil || get.Load() != 5 || dials.Load() != 5 {
		t.Fatal("changed pin reused a connection or reached HTTP", err, get.Load(), dials.Load())
	}
}

func expire(a *autoEnrollment) { a.mu.Lock(); a.until = time.Time{}; a.mu.Unlock() }
func testGateway(t *testing.T, dir string, config Config, client *http.Client, ctrl originHTTP, v enrollmentVault) *Relay {
	t.Helper()
	g := &gateway{dir: dir}
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	if _, e := os.Stat(filepath.Join(dir, "config.json")); os.IsNotExist(e) {
		if e = g.saveConnection(config); e != nil {
			t.Fatal(e)
		}
		if e = g.store("mode", "compressed"); e != nil {
			t.Fatal(e)
		}
	}
	r, e := loadGateway(dir, "")
	if e != nil {
		t.Fatal(e)
	}
	r.client = client
	r.gateway.enroll.trusted = ctrl
	r.gateway.enroll.vault = v
	t.Cleanup(func() { _ = r.encoder.Close() })
	return r
}
func localData(t *testing.T, r *Relay, req, out []byte) error {
	t.Helper()
	w, cut := sendLocal(r, "POST", "/v1/compress/responses", req, map[string]string{"Authorization": "Bearer synthetic-MODEL-secret", "Content-Type": "application/json"})
	if cut || w.Code != 200 || !bytes.Equal(w.Body.Bytes(), out) {
		return fmt.Errorf("bad payload: status=%d len=%d cut=%t", w.Code, w.Body.Len(), cut)
	}
	return nil
}
func TestTrustedOriginPackagedFiveDeviceLifecycle(t *testing.T) {
	pkg := os.Getenv("RELAY_TEST_PACKAGE")
	if pkg == "" {
		t.Skip("set RELAY_TEST_PACKAGE to packaged RS plugin")
	}
	for _, mode := range []string{"standard", "forward-secret"} {
		t.Run(mode, func(t *testing.T) {
			cert, key, roots := testCA(t, []string{testOrigin})
			listen := port(t)
			disk := t.TempDir()
			os.Chmod(disk, 0700)
			stress := map[string]any{"pair-origin-listen": listen, "pair-origin-cert": cert, "pair-origin-key": key, "pair-origin-trusted-bearer": true, "fixtureState": disk}
			if mode == "forward-secret" {
				var s [64]byte
				rand.Read(s[:])
				stress["inner-key"] = pairPrefix + base64.RawURLEncoding.EncodeToString(s[:])
			}
			f := startConfiguredFixture(t, pkg, mode, testRemote, false, stress)
			req, out := corpus()
			var paused atomic.Bool
			var recipient atomic.Pointer[livePlugin]
			recipient.Store(f)
			started, release := make(chan struct{}, 8), make(chan struct{})
			var once sync.Once
			defer once.Do(func() { close(release) })
			var everRaw, hellos atomic.Int64
			var dataHits atomic.Int64
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				q := fixtureRequest{Method: r.Method, Path: r.URL.RequestURI(), Headers: r.Header, Body: b, Response: out}
				if !strings.Contains(q.Path, "/.inner/") {
					everRaw.Add(1)
				}
				if strings.HasSuffix(q.Path, "/hello") {
					hellos.Add(1)
				}
				z, e := recipient.Load().call(q)
				if e != nil {
					t.Error(e)
					w.WriteHeader(500)
					return
				}
				for k, vs := range z.Headers {
					for _, v := range vs {
						w.Header().Add(k, v)
					}
				}
				w.WriteHeader(z.Status)
				if z.ModelCalls > 0 {
					dataHits.Add(1)
				}
				if paused.Load() && z.ModelCalls > 0 && len(z.Body) > 5 {
					p := len(z.Body) / 2
					_, _ = w.Write(z.Body[:p])
					w.(http.Flusher).Flush()
					started <- struct{}{}
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
					_, _ = w.Write(z.Body[p:])
					return
				}
				_, _ = w.Write(z.Body)
			}))
			defer srv.Close()
			dt := srv.Client().Transport.(*http.Transport).Clone()
			dt.DialContext = dialAddr(srv.Listener.Addr().String(), nil)
			dt.TLSClientConfig = dt.TLSClientConfig.Clone()
			dt.TLSClientConfig.ServerName = "example.com"
			client := &http.Client{Transport: dt}
			ctx := context.Background()
			cfg := Config{Remote: testRemote, Key: fixtureBearer, Revision: 1}
			type dev struct {
				r     *Relay
				dir   string
				ctrl  originHTTP
				v     *testVault
				dials *atomic.Int64
			}
			device := func(dir string, v *testVault) dev {
				n := &atomic.Int64{}
				o := originHTTP{roots: roots, dial: dialAddr(listen, n)}
				return dev{r: testGateway(t, dir, cfg, client, o, v), dir: dir, ctrl: o, v: v, dials: n}
			}
			enroll := func(d dev) {
				t.Helper()
				g := d.r.gateway
				before, _ := g.read("config.json")
				if p := d.r.probe(ctx, cfg); p != "pair_enable_required" || d.dials.Load() != 1 {
					t.Fatal("discovery should be one public request only", p, d.dials.Load())
				}
				if s, need := g.enroll.display(cfg); s != mode || !need {
					t.Fatal("button state", s, need)
				}
				res := g.update(d.r, "test", Command{Op: "enable_encryption"})
				if !res.OK {
					t.Fatalf("enable failed: %s", res.Code)
				}
				if d.dials.Load() != 3 {
					t.Fatal("one authenticated provisioning expected", d.dials.Load())
				}
				after, _ := g.read("config.json")
				if before != after {
					t.Fatal("existing endpoint/bearer was rewritten")
				}
				if s, need := g.enroll.display(cfg); s != mode || need {
					t.Fatal("enrolled state")
				}
				if mode == "forward-secret" {
					fs, _ := os.ReadDir(d.dir)
					for _, p := range fs {
						b, _ := os.ReadFile(filepath.Join(d.dir, p.Name()))
						if bytes.Contains(b, []byte(stress["inner-key"].(string))) {
							t.Fatal("high secret persisted outside vault")
						}
					}
				}
			}
			a := device(t.TempDir(), &testVault{})
			enroll(a)
			ds := []dev{a}
			errc := make(chan error, 8)
			paused.Store(true)
			go func() { errc <- localData(t, a.r, req, out) }()
			select {
			case <-started:
			case <-time.After(6 * time.Second):
				t.Fatal("A stream not active")
			}
			for i := 1; i < 5; i++ {
				b := device(t.TempDir(), &testVault{})
				enroll(b)
				ds = append(ds, b)
				if i < 4 {
					go func(d dev) { errc <- localData(t, d.r, req, out) }(b)
					select {
					case <-started:
					case <-time.After(6 * time.Second):
						t.Fatal("stream not active")
					}
				}
			}
			b := device(t.TempDir(), &testVault{})
			enroll(b)
			ds = append(ds, b)
			original := ds[4]
			ds[4] = device(t.TempDir(), &testVault{})
			enroll(ds[4])
			paused.Store(false)
			once.Do(func() { close(release) })
			for i := 0; i < 4; i++ {
				if e := <-errc; e != nil {
					t.Fatal(e)
				}
			}
			base, _ := a.r.gateway.enroll.disk(cfg)
			for _, d := range append(ds, original) {
				v, e := d.r.gateway.enroll.disk(cfg)
				if e != nil || v.Pin != base.Pin || v.Medium != base.Medium || v.HighInVault != base.HighInVault {
					t.Fatal("adding a device changed stable RS profile")
				}
				if mode == "forward-secret" {
					secret, e := d.v.get(v.Binding)
					if !v.HighInVault || e != nil || secret != stress["inner-key"] {
						t.Fatal("stored group profile mismatch")
					}
				}
				before := d.dials.Load()
				if e := localData(t, d.r, req, out); e != nil || d.dials.Load() != before {
					t.Fatal("warm data/provisioning", e)
				}
			}
			// Recreate the gateway from persisted settings and an independently retained per-device vault.
			ar := device(a.dir, a.v)
			if e := localData(t, ar.r, req, out); e != nil || ar.dials.Load() != 1 {
				t.Fatal("restart should discover policy only and use existing enrollment", e, ar.dials.Load())
			}
			if everRaw.Load() != 0 {
				t.Fatal("plaintext reached data endpoint")
			}
			t.Logf("%s: 5 devices + sixth + isolated reinstall; 4 overlapping held SSE; independent protected sessions, shared stable profile, device reload one public discovery/no provisioning; %d successful deliveries, %d Noise hello", mode, dataHits.Load(), hellos.Load())
			// New control listener with the same pinned TLS identity and proven policy change to off.
			listenOff := port(t)
			offCfg := map[string]any{}
			for k, v := range stress {
				offCfg[k] = v
			}
			offCfg["pair-origin-listen"] = listenOff
			old := recipient.Load()
			off := startConfiguredFixture(t, pkg, "off", testRemote, true, offCfg)
			recipient.Store(off)
			ar.r.gateway.enroll.trusted.dial = dialAddr(listenOff, nil)
			if mode == "forward-secret" {
				ar.r.gateway.enroll.vault = &testVault{}
			}
			expire(ar.r.gateway.enroll)
			if rr := ar.r.gateway.enroll.update(ctx, cfg, true); rr != "pair_not_required" {
				t.Fatal("stale enable click on now-off", rr)
			}
			if e := localData(t, ar.r, req, out); e != nil || everRaw.Load() == 0 {
				t.Fatal("verified off transition did not work", e)
			}
			recipient.Store(old)
			ar.r.gateway.enroll.trusted.dial = dialAddr(listen, ar.dials)
			expire(ar.r.gateway.enroll)
			if mode == "forward-secret" {
				before := ar.dials.Load()
				if r := ar.r.probe(ctx, cfg); r != "pair_vault_unavailable" || ar.dials.Load() != before+1 {
					t.Fatal("missing high vault must refuse, no new provisioning", r)
				}
				ar.r.gateway.enroll.vault = a.v
				expire(ar.r.gateway.enroll)
			}
			pr := ar.r.probe(ctx, cfg)
			if pr != "reachable" {
				t.Fatal("verified policy switched back", pr)
			}
			badC, badK, _ := testCA(t, []string{testOrigin})
			badAddr := port(t)
			badOpts := map[string]any{}
			for k, v := range stress {
				badOpts[k] = v
			}
			badOpts["pair-origin-cert"] = badC
			badOpts["pair-origin-key"] = badK
			badOpts["pair-origin-listen"] = badAddr
			_ = startConfiguredFixture(t, pkg, "off", testRemote, true, badOpts)
			ar.r.gateway.enroll.trusted.dial = dialAddr(badAddr, nil)
			expire(ar.r.gateway.enroll)
			oldRaw := everRaw.Load()
			if pr = ar.r.probe(ctx, cfg); pr != "pair_origin_unverified" || everRaw.Load() != oldRaw {
				t.Fatal("changed origin permitted downgrade", pr)
			}
			// A missing peer state file with surviving pin cannot silently create a new identity.
			path := filepath.Join(a.dir, "origin-"+enrollmentBinding(cfg)+".json")
			if e := os.Remove(path); e != nil {
				t.Fatal(e)
			}
			expire(a.r.gateway.enroll)
			if a.r.probe(ctx, cfg) != "pair_state_invalid" {
				t.Fatal("missing enrolled state regenerated")
			}
		})
	}
}

func TestOldPeerUnchangedAcrossAllRSPolicies(t *testing.T) {
	pkg, old := os.Getenv("RELAY_TEST_PACKAGE"), os.Getenv("RELAY_REFERENCE_ORCA")
	if pkg == "" || old == "" {
		t.Skip("set candidate RS and actual reference Orca archive")
	}
	off := startFixture(t, pkg, "off")
	std := startFixture(t, pkg, "standard")
	high := startFixture(t, pkg, "forward-secret")
	q, out := corpus()
	var active atomic.Pointer[livePlugin]
	active.Store(off)
	var unexpected atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if !strings.HasPrefix(r.URL.Path, "/v1/compress/") || strings.Contains(r.URL.Path, "/.inner/") || r.Header.Get("X-Relay-Key") != fixtureBearer || r.Header.Get("X-Cre-Session") != "" {
			unexpected.Add(1)
		}
		_ = active.Load().pipe(fixtureRequest{Method: r.Method, Path: r.URL.RequestURI(), Headers: r.Header, Body: b, Response: out}, w)
	}))
	defer srv.Close()
	bin := readZipPeer(t, old)
	cmd, stop := launchZip(t, bin, fixtureBearer, srv, true)
	defer stop()
	client := &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{Proxy: nil}}
	defer client.CloseIdleConnections()
	for _, test := range []struct {
		p     *livePlugin
		ok    bool
		label string
	}{{off, true, "off-before"}, {std, false, "standard"}, {high, false, "forward-secret"}, {off, true, "off-after"}} {
		active.Store(test.p)
		ok, _, _ := externalOffer(client, q, out)
		if ok != test.ok {
			t.Fatalf("same old client PID %d: %s got %t", cmd.Process.Pid, test.label, ok)
		}
	}
	if unexpected.Load() != 0 {
		t.Fatal("old client used a different route/header/handshake")
	}
	t.Logf("one stock 0.2.0 Orca process PID %d, same saved URL + bearer: OFF stream exact, standard rejected, forward-secret rejected, OFF stream exact; no reconfigure/restart; real current plugin executables on protocol-7 host fixture", cmd.Process.Pid)
}

// This helper runs as a second OS process; tests inject ONLY the disposable TLS root and
// loopback destinations. Neither the production trust store nor user's crypto settings are changed.
func TestDisposableEnrollmentPeerProcess(t *testing.T) {
	phase := os.Getenv("RELAY_TEST_PEER_PHASE")
	if phase == "" {
		t.Skip("subprocess only")
	}
	dir := os.Getenv("RELAY_TEST_DEVICE_DIR")
	dataURL := os.Getenv("RELAY_TEST_DATA_ADDR")
	origin := os.Getenv("RELAY_TEST_CONTROL_ADDR")
	load := func(key string) *x509.CertPool {
		x := x509.NewCertPool()
		b, e := os.ReadFile(os.Getenv(key))
		if e != nil || !x.AppendCertsFromPEM(b) {
			t.Fatal("test root")
		}
		return x
	}
	var control atomic.Int64
	client := &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: dialAddr(dataURL, nil), TLSClientConfig: &tls.Config{RootCAs: load("RELAY_TEST_DATA_CA"), ServerName: "example.com"}}}
	cfg := Config{Remote: testRemote, Key: fixtureBearer, Revision: 1}
	r := testGateway(t, dir, cfg, client, originHTTP{roots: load("RELAY_TEST_CONTROL_CA"), dial: dialAddr(origin, &control)}, osEnrollmentVault{})
	if phase == "click" {
		res := r.gateway.update(r, "process", Command{Op: "enable_encryption"})
		if !res.OK || control.Load() != 2 {
			t.Fatalf("fresh click %s calls %d", res.Code, control.Load())
		}
	}
	q, out := corpus()
	if e := localData(t, r, q, out); e != nil {
		t.Fatal(e)
	}
	if phase == "restart" && control.Load() != 1 {
		t.Fatal("unexpected re-provisioning", control.Load())
	}
	t.Logf("PID=%d %s control=%d model=byte-exact", os.Getpid(), phase, control.Load())
}
func TestActualProcessRestart(t *testing.T) {
	pkg := os.Getenv("RELAY_TEST_PACKAGE")
	if pkg == "" {
		t.Skip("set candidate archive")
	}
	for _, mode := range []string{"standard", "forward-secret"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "forward-secret" && os.Getenv("RELAY_TEST_KEYRING_DISPOSABLE") != "1" {
				t.Skip("requires a disposable isolated Secret Service instance; never run against a real desktop vault")
			}
			cert, key, _ := testCA(t, []string{testOrigin})
			rsDir := t.TempDir()
			os.Chmod(rsDir, 0700)
			opts := map[string]any{"pair-origin-cert": cert, "pair-origin-key": key, "pair-origin-trusted-bearer": true, "fixtureState": rsDir}
			if mode == "forward-secret" {
				var s [64]byte
				rand.Read(s[:])
				opts["inner-key"] = pairPrefix + base64.RawURLEncoding.EncodeToString(s[:])
			}
			dir := t.TempDir()
			os.Chmod(dir, 0700)
			var serving atomic.Pointer[livePlugin]
			var hello atomic.Int64
			_, out := corpus()
			s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				if strings.HasSuffix(r.URL.Path, "/hello") {
					hello.Add(1)
				}
				if !strings.Contains(r.URL.Path, "/.inner/") {
					t.Error("unexpected plaintext path")
				}
				_ = serving.Load().pipe(fixtureRequest{Method: r.Method, Path: r.URL.RequestURI(), Headers: r.Header, Body: b, Response: out}, w)
			}))
			defer s.Close()
			dataCA := filepath.Join(t.TempDir(), "data-ca.pem")
			if e := os.WriteFile(dataCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0600); e != nil {
				t.Fatal(e)
			}
			before := int64(0)
			for _, phase := range []string{"click", "restart"} {
				addr := port(t)
				opts["pair-origin-listen"] = addr
				f := startConfiguredFixture(t, pkg, mode, testRemote, false, opts)
				serving.Store(f)
				cmd := exec.Command(os.Args[0], "-test.run=^TestDisposableEnrollmentPeerProcess$", "-test.v")
				cmd.Env = append(os.Environ(), "RELAY_TEST_PEER_PHASE="+phase, "RELAY_TEST_DEVICE_DIR="+dir, "RELAY_TEST_DATA_ADDR="+s.Listener.Addr().String(), "RELAY_TEST_DATA_CA="+dataCA, "RELAY_TEST_CONTROL_ADDR="+addr, "RELAY_TEST_CONTROL_CA="+cert+".ca")
				msg, e := cmd.CombinedOutput()
				if e != nil {
					t.Fatalf("%s: %v %s", phase, e, msg)
				}
				for _, v := range strings.Split(string(msg), "\n") {
					if strings.Contains(v, "PID=") {
						t.Log(strings.TrimSpace(v))
					}
				}
				if mode == "forward-secret" && hello.Load() != before+1 {
					t.Fatal("high session was not freshly established after process start")
				}
				before = hello.Load()
				f.stop()
			}
			if mode == "forward-secret" {
				fs, _ := os.ReadDir(dir)
				for _, p := range fs {
					b, _ := os.ReadFile(filepath.Join(dir, p.Name()))
					if bytes.Contains(b, []byte(opts["inner-key"].(string))) {
						t.Fatal("secret in device files")
					}
				}
			}
			t.Log("both native RS plugin and native peer process stopped/restarted; no click, model stream byte-exact; durable identities retained")
		})
	}
}

func TestFreshLegacyIsScopedAndRequiresExplicitConsent(t *testing.T) {
	d := t.TempDir()
	if e := os.Chmod(d, 0700); e != nil {
		t.Fatal(e)
	}
	r, e := loadGateway(d, testRemote)
	if e != nil {
		t.Fatal(e)
	}
	a := r.gateway.enroll
	absent := func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.DNSError{IsNotFound: true, Err: "no such host"}
	}
	a.trusted.dial = absent
	c := Config{Remote: testRemote, Key: fixtureBearer, Revision: 1}
	if s := a.update(context.Background(), c, false); s != "pair_legacy_consent_required" {
		t.Fatal(s)
	}
	if e = r.gateway.saveConnection(c); e != nil {
		t.Fatal(e)
	}
	if e = r.gateway.store("mode", "compressed"); e != nil {
		t.Fatal(e)
	}
	r, e = loadGateway(d, "")
	if e != nil {
		t.Fatal(e)
	}
	a = r.gateway.enroll
	a.trusted.dial = absent
	if s := a.update(context.Background(), c, false); s != "pair_legacy_consent_required" {
		t.Fatal("restart implicitly authorized", s)
	}
	if s := a.consentLegacy(context.Background(), c); s != "" {
		t.Fatal(s)
	}
	cc, mode, reason := a.effective(context.Background(), c)
	if reason != "" || mode != "legacy-unverified" || cc.Key != c.Key {
		t.Fatal(mode, reason)
	}
	if code := a.update(context.Background(), c, true); code != "pair_origin_unverified" {
		t.Fatalf("legacy-only route claimed protected enrollment: %q", code)
	}
	other := c
	other.Remote = "https://other.example.invalid/v1/compress"
	if s := a.update(context.Background(), other, false); s != "pair_legacy_consent_required" {
		t.Fatal("consent transposed", s)
	}
	r, e = loadGateway(d, "")
	if e != nil {
		t.Fatal(e)
	}
	a = r.gateway.enroll
	a.trusted.dial = absent
	if _, m, s := a.effective(context.Background(), c); s != "" || m != "legacy-unverified" {
		t.Fatal("consent was not persistent", m, s)
	}
	pin := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	if e = a.save(enrollmentFile{Endpoint: c.Remote, Binding: enrollmentBinding(c), Pin: pin}); e != nil {
		t.Fatal(e)
	}
	a.mu.Lock()
	a.until = time.Time{}
	a.mu.Unlock()
	if s := a.consentLegacy(context.Background(), c); s != "pair_origin_unverified" {
		t.Fatal("pinned connection accepted legacy", s)
	}
}

// Wait across the *real* 40s policy lease and periodic refresh, not a synthetic clock advance.
// Synthetic CA/model; counters include TLS handshake and record bytes but exclude IP/TCP headers.
func TestTimedGatewayPolicyAccounting(t *testing.T) {
	p := os.Getenv("RELAY_TEST_PACKAGE")
	if p == "" || os.Getenv("RELAY_WALL_POLICY") != "1" {
		t.Skip("set RELAY_WALL_POLICY=1 and RELAY_TEST_PACKAGE (about 90s)")
	}
	for _, mode := range []string{"off", "standard", "forward-secret"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			cert, key, roots := testCA(t, []string{testOrigin})
			direct := port(t)
			cfg := map[string]any{"pair-origin-listen": direct, "pair-origin-cert": cert, "pair-origin-key": key, "pair-origin-trusted-bearer": true}
			if mode == "forward-secret" {
				var s [64]byte
				rand.Read(s[:])
				cfg["inner-key"] = pairPrefix + base64.RawURLEncoding.EncodeToString(s[:])
			}
			f := startConfiguredFixture(t, p, mode, testRemote, false, cfg)
			b, want := corpus()
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				_ = f.pipe(fixtureRequest{Method: r.Method, Path: r.URL.RequestURI(), Headers: r.Header, Body: raw, Response: want, Chunk: 620, PauseMS: 1}, w)
			}))
			link := &measuredListener{Listener: srv.Listener}
			srv.Listener = link
			srv.StartTLS()
			defer srv.Close()
			tr := srv.Client().Transport.(*http.Transport).Clone()
			tr.DialContext = dialAddr(srv.Listener.Addr().String(), nil)
			tr.TLSClientConfig = tr.TLSClientConfig.Clone()
			tr.TLSClientConfig.ServerName = "example.com"
			cl := &http.Client{Transport: tr}
			defer cl.CloseIdleConnections()
			var cu, cd, connections atomic.Uint64
			control := originHTTP{roots: roots, sessions: tls.NewLRUClientSessionCache(8), pool: &originPool{}, dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
				c, e := (&net.Dialer{}).DialContext(ctx, "tcp", direct)
				if e != nil {
					return nil, e
				}
				connections.Add(1)
				return measuredConn{c, &cd, &cu}, nil
			}}
			c := Config{Remote: testRemote, Key: fixtureBearer, Revision: 1}
			r := testGateway(t, t.TempDir(), c, cl, control, &testVault{})
			initial := r.probe(context.Background(), c)
			if mode == "off" {
				if initial != "reachable" {
					t.Fatal(initial)
				}
			} else {
				if initial != "pair_enable_required" {
					t.Fatal(initial)
				}
				if a := r.gateway.update(r, "fixture", Command{Op: "enable_encryption"}); !a.OK {
					t.Fatal(a.Code)
				}
			}
			if e := localData(t, r, b, want); e != nil {
				t.Fatal(e)
			}
			done := make(chan struct{})
			defer close(done)
			go r.watchPolicy(done)
			u0, d0, cu0, cd0, cn0 := link.up.Load(), link.down.Load(), cu.Load(), cd.Load(), connections.Load()
			var first, gap []float64
			start := time.Now()
			for i := 0; i < 184; i++ {
				time.Sleep(time.Until(start.Add(time.Duration(i) * 500 * time.Millisecond)))
				ok, fi, ga := runOffer(r, b, want, 4*time.Second)
				if !ok {
					t.Fatalf("offer %d failed", i)
				}
				first = append(first, fi)
				gap = append(gap, ga)
			}
			n := connections.Load() - cn0
			if mode == "off" {
				if n == 0 || n >= uint64(len(first)) {
					t.Fatalf("expected the pinned origin to reuse some TLS connections, got %d dials for %d dispatches", n, len(first))
				}
			} else if n < 2 || n > 3 {
				t.Fatalf("expected 2–3 separate protected policy refreshes, got %d", n)
			}
			z := map[string]any{"mode": mode, "successes": len(first), "seconds": time.Since(start).Seconds(), "data_up": link.up.Load() - u0, "data_down": link.down.Load() - d0, "control_up": cu.Load() - cu0, "control_down": cd.Load() - cd0, "control_connections": connections.Load() - cn0, "provision_control_up": cu0, "provision_control_down": cd0, "first_ms": first, "gap_ms": gap}
			raw, _ := json.Marshal(z)
			t.Logf("POLICY_WIRE %s", raw)
		})
	}
}
func TestFreshGatewayLegacyPackage(t *testing.T) {
	pkg := os.Getenv("RELAY_TEST_OLD_PACKAGE")
	if pkg == "" {
		t.Skip("supply historical archive")
	}
	f := startFixture(t, pkg, "legacy")
	b, want := corpus()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = f.pipe(fixtureRequest{Method: r.Method, Path: r.URL.RequestURI(), Headers: r.Header, Body: raw, Response: want}, w)
	}))
	defer srv.Close()
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.DialContext = dialAddr(srv.Listener.Addr().String(), nil)
	tr.TLSClientConfig = tr.TLSClientConfig.Clone()
	tr.TLSClientConfig.ServerName = "example.com"
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	r, e := loadGateway(dir, testRemote)
	if e != nil {
		t.Fatal(e)
	}
	defer r.encoder.Close()
	r.client = &http.Client{Transport: tr}
	defer r.client.CloseIdleConnections()
	r.gateway.enroll.trusted.dial = func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.DNSError{IsNotFound: true, Err: "no such host"}
	}
	c := Config{Remote: testRemote, Key: fixtureBearer, Revision: 1}
	if a := r.gateway.update(r, "test", Command{Op: "save_connection", Config: c}); !a.OK {
		t.Fatal(a.Code)
	}
	if e := localData(t, r, b, want); e == nil {
		t.Fatal("fresh unverified connection sent data")
	}
	if a := r.gateway.update(r, "test", Command{Op: "authorize_legacy"}); !a.OK {
		t.Fatal(a.Code)
	}
	if e := localData(t, r, b, want); e != nil {
		t.Fatal(e)
	}
}

func TestInlineAndBodyProxyConformance(t *testing.T) {
	pkg := os.Getenv("RELAY_TEST_PACKAGE")
	if pkg == "" {
		t.Skip("set RELAY_TEST_PACKAGE")
	}
	for _, tier := range []string{"standard", "forward-secret"} {
		t.Run(tier, func(t *testing.T) {
			f := startFixture(t, pkg, tier)
			req, want := corpus()
			var action atomic.Value
			action.Store("")
			var count, small, large atomic.Int64
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				q := fixtureRequest{Method: r.Method, Path: r.URL.RequestURI(), Headers: r.Header.Clone(), Body: b, Response: want}
				act := action.Load().(string)
				h := q.Headers.Get("X-Cre-Frame")
				if h != "" {
					small.Add(1)
					if len(h) > 384 || len(b) != 0 || strings.Contains(h, "synthetic") {
						t.Error("bad inline envelope")
					}
					switch act {
					case "duplicate":
						q.Headers.Add("X-Cre-Frame", h)
					case "both":
						q.Body = []byte{0}
					case "cap":
						q.Headers.Set("X-Cre-Frame", strings.Repeat("A", 385))
					case "malformed":
						q.Headers.Set("X-Cre-Frame", "!invalid")
					case "stripped":
						q.Headers.Del("X-Cre-Frame")
					}
				} else if strings.HasSuffix(q.Path, "/data") && len(b) > 288 {
					large.Add(1)
				}
				z, e := f.call(q)
				if e != nil {
					t.Error(e)
					w.WriteHeader(500)
					return
				}
				count.Add(int64(z.ModelCalls))
				if act == "lost-completion" && z.ModelCalls > 0 {
					// Only an incomplete authenticated response reaches the peer. No retry is authorized.
					z.Body = z.Body[:len(z.Body)/2]
				}
				for n, vs := range z.Headers {
					for _, v := range vs {
						w.Header().Add(n, v)
					}
				}
				w.WriteHeader(z.Status)
				_, _ = w.Write(z.Body)
			}))
			defer srv.Close()
			key := f.key
			if tier == "standard" {
				_, pin := binding(key)
				key = fixtureBearer + "~" + pin
			}
			c := Config{Remote: srv.URL + "/v1/compress", Key: key, Revision: 1}
			r, e := newRelay(c, srv.Client())
			if e != nil {
				t.Fatal(e)
			}
			defer r.encoder.Close()
			for i := 0; i < 3; i++ {
				if e := localData(t, r, req, want); e != nil {
					t.Fatal(e)
				}
			}
			if small.Load() == 0 {
				t.Fatal("no positive header case")
			}
			payload := make([]byte, 64000)
			if _, e := rand.Read(payload); e != nil {
				t.Fatal(e)
			}
			big, _ := json.Marshal(map[string]string{"input": base64.StdEncoding.EncodeToString(payload)})
			if e := localData(t, r, big, want); e != nil || large.Load() == 0 {
				t.Fatal("large authenticated HTTP body", e)
			}
			for _, kind := range []string{"duplicate", "both", "cap", "malformed", "stripped", "lost-completion"} {
				action.Store("")
				for i := 0; i < 2; i++ {
					if e := localData(t, r, req, want); e != nil {
						t.Fatal(e)
					}
				}
				before := count.Load()
				sm := small.Load()
				action.Store(kind)
				w, cut := sendLocal(r, "POST", "/v1/compress/responses", req, map[string]string{"Authorization": "Bearer synthetic-MODEL-secret", "Content-Type": "application/json"})
				action.Store("")
				expected := int64(0)
				if kind == "lost-completion" {
					expected = 1
				}
				if small.Load() <= sm || count.Load()-before != expected || (!cut && w.Code == 200) || bytes.Contains(w.Body.Bytes(), []byte("[DONE]")) {
					t.Fatalf("%s side effects=%d small=%d status=%d cut=%v", kind, count.Load()-before, small.Load()-sm, w.Code, cut)
				}
			}
		})
	}
}
