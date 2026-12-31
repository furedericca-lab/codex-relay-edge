package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
)

type liveFixture struct{ Pair, Model, Mode string }

func TestIsolatedOfficialRS(t *testing.T) {
	if os.Getenv("ORCA_SYNTHETIC_RS_GATE") != "1" {
		t.Skip("requires the offline stock RS acceptance lab; never point at a real account")
	}
	// The QA harness passes ephemeral credentials by anonymous stdin only.
	var in liveFixture
	if json.NewDecoder(io.LimitReader(os.Stdin, 8192)).Decode(&in) != nil || !validKey(in.Pair) || !strings.HasPrefix(in.Model, "Bearer ") {
		t.Fatal("missing lab config")
	}
	upstream, _ := url.Parse("http://127.0.0.1:18180")
	p := httputil.NewSingleHostReverseProxy(upstream)
	p.FlushInterval = -1
	tls := httptest.NewTLSServer(p)
	defer tls.Close()
	c := Config{tls.URL + "/v1/compress", in.Pair, 1}
	r, e := newRelay(c, tls.Client())
	if e != nil {
		t.Fatal(e)
	}
	defer r.encoder.Close()
	headers := map[string]string{"Authorization": in.Model}
	direct := func(b []byte) []byte {
		q, _ := http.NewRequest("POST", upstream.String()+"/v1/responses", bytes.NewReader(b))
		q.Header.Set("Authorization", in.Model)
		q.Header.Set("Content-Type", "application/json")
		s, e := http.DefaultClient.Do(q)
		if e != nil {
			t.Fatal(e)
		}
		defer s.Body.Close()
		out, _ := io.ReadAll(s.Body)
		if s.StatusCode != 200 {
			t.Fatalf("lab direct status %d", s.StatusCode)
		}
		return out
	}
	if in.Mode == "cut" {
		b := []byte(`{"model":"gpt-5","input":"Synthetic cut","stream":true}`)
		expect := direct(b)
		w, cut := sendLocal(r, "POST", "/v1/compress/responses", b, headers)
		kinds := func(raw []byte) []string {
			var res []string
			for _, l := range strings.Split(string(raw), "\n") {
				if strings.HasPrefix(l, "event: ") {
					res = append(res, strings.TrimSpace(l[7:]))
				}
				if strings.TrimSpace(l) == "data: [DONE]" {
					res = append(res, "[DONE]")
				}
			}
			return res
		}
		dk, pk := kinds(expect), kinds(w.Body.Bytes())
		t.Logf("real model cut: direct %d %v, via %d %v, abort=%v", len(expect), dk, w.Body.Len(), pk, cut)
		for _, k := range pk {
			if k == "response.completed" {
				t.Fatalf("unexpected success terminal under cut: %s", k)
			}
		}
		if !bytes.Equal(expect, w.Body.Bytes()) || r.stats.view(1, "test").LastError != "model_stream_error" || !slices.Contains(pk, "response.failed") || !slices.Contains(pk, "response.output_text.delta") || strings.Join(pk, "|") != strings.Join(dk, "|") {
			t.Fatal("partial SSE differs from direct or lost text")
		}
		return
	}
	if r.probe(context.Background(), c) != "reachable" {
		t.Fatal("RS did not accept probe")
	}
	bad := c
	bad.Key = strings.Repeat("z", 39)
	if got := r.probe(context.Background(), bad); (isEnrollment(in.Pair) && got == "reachable") || (!isEnrollment(in.Pair) && got != "pair_auth_failed") {
		t.Fatal("real bad key not rejected")
	}
	mk := func(s string) []byte {
		b, _ := json.Marshal(struct {
			Model  string `json:"model"`
			Input  string `json:"input"`
			Stream bool   `json:"stream"`
		}{"gpt-5", strings.Repeat("rain blue yellow ", 2000) + s, true})
		return b
	}
	b := mk("A")
	path := "/v1/compress/responses"
	for i := 0; i < 3; i++ {
		if i == 1 {
			b = mk("B")
		}
		if i == 2 {
			b = mk("C")
			h := http.Header{}
			h.Set("Authorization", in.Model)
			sc := scope(h, "POST", path)
			r.hist.put(sc, "up", mk("never offered in this lab"))
		}
		before := r.stats.view(1, "test")
		expect := direct(b)
		w, cut := sendLocal(r, "POST", path, b, headers)
		after := r.stats.view(1, "test")
		if cut || w.Code != 200 || !bytes.Equal(expect, w.Body.Bytes()) || !bytes.Contains(expect, []byte("response.completed")) {
			t.Fatalf("real round %d status=%d abort=%v expected=%d got=%d", i, w.Code, cut, len(expect), w.Body.Len())
		}
		sum := sha256.Sum256(expect)
		t.Logf("real RS round=%d raw=%d up-body=%d down-body=%d retries=%d exactSSE=%s", i, len(b), after.Up-before.Up, after.Down-before.Down, after.Retry-before.Retry, hex.EncodeToString(sum[:]))
		if i == 2 && after.Retry != before.Retry+1 {
			t.Fatal("miss replay not observed")
		}
	}
	noModel, _ := sendLocal(r, "GET", "/v1/compress/models", nil, map[string]string{"Authorization": "Bearer invalid-fixture-model"})
	if noModel.Code != 401 && noModel.Code != 403 {
		t.Fatalf("RS model auth status=%d", noModel.Code)
	}
}
