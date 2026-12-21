package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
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
	"testing"
	"time"
)

const fixtureBearer = "synthetic-012345678901234567890123456789012345"

type fixtureRequest struct {
	Method   string      `json:"method"`
	Path     string      `json:"path"`
	Headers  http.Header `json:"headers"`
	Body     []byte      `json:"body"`
	Response []byte      `json:"response,omitempty"`
	Stage    string      `json:"stage,omitempty"`
	Early    bool        `json:"early,omitempty"`
	Chunk    int         `json:"chunk,omitempty"`
	PauseMS  int         `json:"pauseMs,omitempty"`
}
type fixtureResult struct {
	PID        int
	Status     int
	Headers    http.Header
	Body       []byte
	ModelCalls int
	AuthOK     bool
}
type livePlugin struct {
	sync.Mutex
	stopOnce sync.Once
	in       io.WriteCloser
	out      *bufio.Reader
	cmd      *exec.Cmd
	key      string
	group    string
	card     string
	t        *testing.T
}

func port(t *testing.T) string {
	t.Helper()
	var ip = [4]byte{127}
	rand.Read(ip[1:])
	listener, err := net.Listen("tcp4", net.JoinHostPort(net.IP(ip[:]).String(), "9443"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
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

func startFixture(t *testing.T, pkg, mode string) *livePlugin {
	return startFixtureAt(t, pkg, mode, "", false)
}
func startFixtureAt(t *testing.T, pkg, mode, endpoint string, noExtraCredential bool) *livePlugin {
	var opts map[string]any
	if mode == "standard" || mode == "forward-secret" {
		cert, key, _ := testCA(t, []string{"relay-pair.synthetic.invalid"})
		opts = map[string]any{"pair-origin-listen": port(t), "pair-origin-cert": cert, "pair-origin-key": key, "pair-origin-trusted-bearer": true}
	}
	return startConfiguredFixture(t, pkg, mode, endpoint, noExtraCredential, opts)
}
func startConfiguredFixture(t *testing.T, pkg, mode, endpoint string, noExtraCredential bool, opts map[string]any) *livePlugin {
	t.Helper()
	path, e := filepath.Abs(pkg)
	if e != nil {
		t.Fatal(e)
	}
	p := exec.Command("python3", "../../tests/rs_sdk_fixture.py", path, mode)
	in, _ := p.StdinPipe()
	out, _ := p.StdoutPipe()
	p.Stderr = os.Stderr
	if e = p.Start(); e != nil {
		t.Fatal(e)
	}
	var m [64]byte
	rand.Read(m[:])
	f := &livePlugin{in: in, out: bufio.NewReader(out), cmd: p, key: "cre2." + base64.RawURLEncoding.EncodeToString(m[:]), t: t}
	cfg := map[string]any{"relay-key": fixtureBearer}
	if endpoint != "" {
		cfg["inner-public-endpoint"] = endpoint
	}
	if mode != "legacy" && !noExtraCredential {
		cfg["inner-key"] = f.key
		f.group = f.key
	}
	for k, v := range opts {
		cfg[k] = v
	}
	json.NewEncoder(in).Encode(cfg)
	v, e := f.out.ReadString('\n')
	if e != nil || v != "ready\n" {
		t.Fatal("fixture startup", e, v)
	}
	t.Cleanup(f.stop)
	if mode == "standard" {
		z, e := f.call(fixtureRequest{Stage: "management", Method: "GET", Path: "transport"})
		var conf struct {
			Key     string `json:"medium_public_key"`
			Version int    `json:"key_version"`
		}
		_ = json.Unmarshal(z.Body, &conf)
		if e != nil || z.Status != 200 || conf.Version != 1 || !strings.HasPrefix(conf.Key, "cre2.pub.") {
			t.Fatalf("management public identity %d %s %v", z.Status, z.Body, e)
		}
		f.card = conf.Key
		pk, _, _ := strings.Cut(strings.TrimPrefix(conf.Key, "cre2.pub."), ".")
		f.key = fixtureBearer + "~" + pk
	}
	return f
}
func (f *livePlugin) stop() { f.stopOnce.Do(func() { _ = f.in.Close(); _ = f.cmd.Wait() }) }
func (f *livePlugin) call(q fixtureRequest) (fixtureResult, error) {
	f.Lock()
	defer f.Unlock()
	v := fixtureResult{}
	if e := json.NewEncoder(f.in).Encode(q); e != nil {
		return v, e
	}
	buf, e := f.out.ReadBytes('\n')
	if e == nil {
		e = json.Unmarshal(buf, &v)
	}
	return v, e
}
func TestPackagedInnerTransport(t *testing.T) {
	pkg := os.Getenv("RELAY_TEST_PACKAGE")
	if pkg == "" {
		t.Skip("set RELAY_TEST_PACKAGE to an installable RS plugin archive")
	}
	for _, mode := range []string{"off", "standard", "forward-secret", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			path := pkg
			if mode == "legacy" {
				path = os.Getenv("RELAY_TEST_OLD_PACKAGE")
				if path == "" {
					t.Skip("stock old archive not supplied")
				}
			}
			f := startFixture(t, path, mode)
			var hellos, transfers, plaintext, calls int
			var mutation string
			var prev fixtureRequest
			wanted := []byte("event: response.output_text.delta\r\ndata: {\"delta\":\"synthetic-CONTENT-ZZZ\"}\r\n\r\ndata: [DONE]\n\n")
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				q := fixtureRequest{Method: r.Method, Path: r.URL.RequestURI(), Headers: r.Header, Body: b, Response: wanted}
				if strings.HasSuffix(q.Path, "/hello") {
					hellos++
				}
				if strings.HasSuffix(q.Path, "/.inner/data") || strings.HasSuffix(q.Path, "/.inner/first") {
					transfers++
					prev = q
				}
				for _, v := range []string{f.key, fixtureBearer, "Bearer synthetic-MODEL-secret", "synthetic-CONTENT-ZZZ", "synthetic-request-payload"} {
					hdr, _ := json.Marshal(r.Header)
					if bytes.Contains(b, []byte(v)) || bytes.Contains(hdr, []byte(v)) {
						plaintext++
					}
				}
				if mutation == "legacy" && strings.HasSuffix(q.Path, "/hello") {
					w.WriteHeader(404)
					return
				}
				if mutation == "alterUpload" && (strings.HasSuffix(q.Path, "/data") || strings.HasSuffix(q.Path, "/first")) {
					if len(b) > 0 {
						b[len(b)-1] ^= 1
					} else {
						enc, x := base64.RawURLEncoding.DecodeString(q.Headers.Get("X-Cre-Frame"))
						if x != nil || len(enc) == 0 {
							t.Error("missing authenticated frame")
							w.WriteHeader(500)
							return
						}
						enc[len(enc)-1] ^= 1
						q.Headers.Set("X-Cre-Frame", base64.RawURLEncoding.EncodeToString(enc))
					}
				}
				z, e := f.call(q)
				if e != nil {
					t.Error(e)
					w.WriteHeader(500)
					return
				}
				calls += z.ModelCalls
				if z.ModelCalls > 0 && !z.AuthOK {
					t.Error("model token changed")
				}
				if (mode == "standard" || mode == "forward-secret") && z.Status == 200 && (strings.HasSuffix(q.Path, "/data") || strings.HasSuffix(q.Path, "/first")) {
					if bytes.Contains(z.Body, []byte("synthetic-CONTENT-ZZZ")) || bytes.Contains(z.Body, []byte("[DONE]")) || z.Headers.Get("X-Relay-Codec") != "" {
						t.Error("TLS intermediary saw response plaintext or metadata")
					}
				}
				if mutation == "alterHello" && strings.HasSuffix(q.Path, "/hello") && len(z.Body) > 3 {
					z.Body[len(z.Body)-1] ^= 1
				}
				if mutation == "cut" && (strings.HasSuffix(q.Path, "/data") || strings.HasSuffix(q.Path, "/first")) && len(z.Body) > 20 {
					z.Body = z.Body[:len(z.Body)-12]
				}
				if mutation == "alterDown" && (strings.HasSuffix(q.Path, "/data") || strings.HasSuffix(q.Path, "/first")) && len(z.Body) > 20 {
					z.Body[len(z.Body)-3] ^= 1
				}
				for k, v := range z.Headers {
					for _, value := range v {
						w.Header().Add(k, value)
					}
				}
				w.WriteHeader(z.Status)
				w.Write(z.Body)
			}))
			defer srv.Close()
			if mode == "off" || mode == "standard" {
				// Even the genuine high-group credential cannot obtain a bearer or lower policy on the data route.
				gold := Config{Remote: srv.URL + "/v1/compress", Key: f.group, Revision: 1}
				gr, err := newRelay(gold, srv.Client())
				if err != nil {
					t.Fatal(err)
				}
				if _, err = gr.innerSession(context.Background(), gold); err == nil || calls != 0 {
					t.Fatal("data hello accepted a non-forward policy")
				}
				gr.encoder.Close()
				hellos = 0
			}
			key := f.key
			if mode == "legacy" || mode == "off" {
				key = fixtureBearer
			}
			c := Config{Remote: srv.URL + "/v1/compress", Key: key, Revision: 1}
			r, e := newRelay(c, srv.Client())
			if e != nil {
				t.Fatal(e)
			}
			defer r.encoder.Close()
			send := func() (*httptest.ResponseRecorder, bool) {
				return sendLocal(r, "POST", "/v1/compress/responses", []byte(`{"input":"synthetic-request-payload"}`), map[string]string{"Authorization": "Bearer synthetic-MODEL-secret", "Content-Type": "application/json"})
			}
			for n := 0; n < 3; n++ {
				w, cut := send()
				if cut || w.Code != 200 || !bytes.Equal(w.Body.Bytes(), wanted) {
					t.Fatalf("SSE mismatch; status=%d cut=%v app=%s", w.Code, cut, w.Body.String())
				}
			}
			if calls != 3 {
				t.Fatalf("model calls=%d", calls)
			}
			if mode == "legacy" || mode == "off" {
				if mode == "legacy" && hellos != 0 {
					t.Fatal("legacy pair emitted a hello")
				}
				old := c
				old.Key = fixtureBearer
				if r.probe(context.Background(), old) != "reachable" {
					t.Fatal("legacy-key compatibility")
				}
				return
			}
			wantHello := 1
			if mode == "standard" {
				wantHello = 0
			}
			if plaintext != 0 || hellos != wantHello || transfers != 3 {
				t.Fatalf("clear=%d hellos=%d data=%d", plaintext, hellos, transfers)
			}
			if status, e := f.call(fixtureRequest{Stage: "management"}); e != nil || status.Status != 200 || !bytes.Contains(status.Body, []byte("authenticated_requests")) {
				t.Fatalf("management page state: %v/%s", e, status.Body)
			}
			replay, e := f.call(prev)
			if e != nil || replay.Status != 401 || replay.ModelCalls != 0 {
				t.Fatal("one-time handle accepted twice")
			}
			legacy := c
			legacy.Key = fixtureBearer
			lp, _ := newRelay(legacy, srv.Client())
			defer lp.encoder.Close()
			lw, _ := sendLocal(lp, "POST", "/v1/compress/responses", []byte("{}"), map[string]string{})
			if lw.Code != 426 {
				t.Fatalf("old client %d", lw.Code)
			}
			mutations := []string{"legacy", "alterHello", "alterUpload", "cut", "alterDown"}
			if mode == "standard" {
				mutations = []string{"alterUpload", "cut", "alterDown"}
			}
			for _, m := range mutations {
				r.lanes.Lock()
				r.lanes.lanes = nil
				r.lanes.Unlock()
				before := calls
				mutation = m
				w, cut := send()
				if !cut && w.Code == 200 {
					t.Fatalf("%s false success", m)
				}
				if bytes.Contains(w.Body.Bytes(), []byte("[DONE]")) {
					t.Fatalf("%s emitted terminal", m)
				}
				if m != "cut" && m != "alterDown" && calls != before {
					t.Fatalf("%s forwarded", m)
				}
			}
			mutation = ""
			bad := c
			bad.Key = "cre2." + base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 64))
			start := calls
			if r.probe(context.Background(), bad) == "reachable" || calls != start {
				t.Fatal("bad credential accepted")
			}
		})
	}
}

var _ = time.Second
