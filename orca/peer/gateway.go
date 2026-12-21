package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
)

// Only the local control channel can change the gateway destination.
type gateway struct {
	dir        string
	supervised bool
	direct     atomic.Bool
	changes    sync.Mutex
	enroll     *autoEnrollment
}

func (g *gateway) mode() string {
	if g.direct.Load() {
		return "direct"
	}
	return "compressed"
}

func (g *gateway) update(r *Relay, nonce string, m Command) Answer {
	if !g.changes.TryLock() {
		return bad("control_busy")
	}
	defer g.changes.Unlock()
	c, _ := r.snapshot()
	switch m.Op {
	case "authorize_legacy":
		if code := g.enroll.consentLegacy(context.Background(), c); code != "" {
			return bad(code)
		}
		if result := r.probe(context.Background(), c); result != "reachable" {
			return bad(result)
		}
		if g.store("mode", "compressed") != nil {
			return bad("storage_failed")
		}
		g.direct.Store(false)
		r.recordRemote(c.Revision, "reachable")
	case "enable_encryption":
		if g.enroll == nil || !configuredKey(c.Key) {
			return bad("pair_origin_unverified")
		}
		if code := g.enroll.update(context.Background(), c, true); code != "" {
			return bad(code)
		}
		if result := r.probe(context.Background(), c); result != "reachable" {
			return bad(result)
		}
		// No mutation to the original connection file, endpoint, bearer or model configuration.
		if g.store("mode", "compressed") != nil {
			return bad("storage_failed")
		}
		g.direct.Store(false)
		r.recordRemote(c.Revision, "reachable")
	case "save_connection", "pair_connection":
		pair := m.Op == "pair_connection"
		if !pair || m.Config.Key != "" || m.Config.Remote != "" {
			remote, err := cliEndpoint(m.Config.Remote)
			if err != nil {
				return bad("invalid_endpoint")
			}
			if !configuredKey(m.Config.Key) {
				return bad("invalid_pair_key")
			}
			c.Remote, c.Key = remote, m.Config.Key
		}
		c.Revision++
		if pair {
			if g.enroll == nil || !keyRE.MatchString(c.Key) {
				return bad("invalid_pair_key")
			}
			prior, err := g.enroll.disk(c)
			if err != nil || prior.Pin != "" {
				return bad("pair_origin_unverified")
			}
			p, err := bootstrapPolicy(context.Background(), g.enroll.sharedClient, c)
			if err != nil {
				return bad("pair_bootstrap_failed")
			}
			c.Key = p.Material
			if code := g.enroll.update(context.Background(), c, true); code != "" {
				return bad(code)
			}
		}
		// Probe candidates separately: a rejected rotation must not change live status.
		verified := r.probe(context.Background(), c)
		if verified != "reachable" && (pair || (verified != "pair_enable_required" && verified != "pair_legacy_consent_required")) {
			return bad(verified)
		}
		if err := g.saveConnection(c); err != nil {
			if err == errVault {
				return bad("pair_vault_unavailable")
			}
			return bad("storage_failed")
		}
		if r.configure(c) != nil {
			return bad("invalid_revision")
		}
		if isEnrollment(c.Key) || isShared(c.Key) {
			g.direct.Store(false)
		}
		r.recordRemote(c.Revision, verified)
	case "enable", "disable":
		cEff, pol, code := g.enroll.effective(context.Background(), c)
		if m.Op == "disable" && (code != "" || pol == "standard" || pol == "forward-secret" || isEnrollment(cEff.Key)) {
			return bad("protected_route_required")
		}
		mode := "direct"
		if m.Op == "enable" {
			result := r.probe(context.Background(), c)
			r.recordRemote(c.Revision, result)
			if result != "reachable" && result != "pair_enable_required" && result != "pair_legacy_consent_required" {
				return bad(result)
			}
			mode = "compressed"
		}
		if g.store("mode", mode) != nil {
			return bad("storage_failed")
		}
		g.direct.Store(mode == "direct")
	default:
		return bad("unknown_operation")
	}
	return view(r, nonce)
}

// Ordinary HTTPS uses the same origin, header allowlist and SSE handling as
// compressed requests, but never sends pairing credentials or cache metadata.
func (r *Relay) forwardPlain(w http.ResponseWriter, req *http.Request, target string, body []byte, id int64) (string, string) {
	up, err := http.NewRequestWithContext(req.Context(), req.Method, target, bytes.NewReader(body))
	if err != nil {
		fail(w, 400, "INVALID_REQUEST")
		return "error", "invalid_request"
	}
	copyHeaders(up.Header, req.Header, false)
	up.Header.Set("Accept-Encoding", "identity")
	r.stats.bytes(true, len(body))
	res, err := r.client.Do(up)
	if err != nil {
		fail(w, 502, "UPSTREAM_UNREACHABLE")
		return "error", "upstream_unreachable"
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 && res.StatusCode < 400 && res.StatusCode != 304 {
		fail(w, 502, "UPSTREAM_REDIRECT")
		return "error", "upstream_redirect"
	}
	if encoding := res.Header.Get("Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
		fail(w, 502, "UNEXPECTED_ENCODING")
		return "error", "unexpected_encoding"
	}
	copyHeaders(w.Header(), res.Header, true)
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.WriteHeader(res.StatusCode)
	media, _, _ := strings.Cut(res.Header.Get("Content-Type"), ";")
	writer := &flowWriter{dst: w, onText: func() { r.stats.text(id) }, observe: strings.EqualFold(strings.TrimSpace(media), "text/event-stream")}
	r.stats.stream(id)
	n, err := io.Copy(writer, &countReader{r: res.Body, stats: r.stats})
	r.stats.raw(n)
	if err != nil || writer.finish() != nil {
		panic(http.ErrAbortHandler)
	}
	if writer.failed {
		return "error", "model_stream_error"
	}
	if res.StatusCode >= 400 {
		return "error", "model_http_error"
	}
	return "complete", ""
}
