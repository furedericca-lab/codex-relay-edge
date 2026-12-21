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

// Only the opt-in supervised gateway can change transport. Neither the panel
// nor an HTTP client can supply a destination, file path or request to replay.
type gateway struct {
	dir        string
	supervised bool
	direct     atomic.Bool
	changes    sync.Mutex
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
	case "save_key":
		if !keyRE.MatchString(m.Config.Key) {
			return bad("invalid_pair_key")
		}
		c.Key = m.Config.Key
		c.Revision++
		// Probe candidates separately: a rejected rotation must not change live status.
		if result := r.probe(context.Background(), c); result != "reachable" {
			return bad(result)
		}
		if g.store("endpoint", c.Remote) != nil || g.store("realy.key", c.Key) != nil {
			return bad("storage_failed")
		}
		if r.configure(c) != nil {
			return bad("invalid_revision")
		}
		r.recordRemote(c.Revision, "reachable")
	case "enable", "disable":
		mode := "direct"
		if m.Op == "enable" {
			result := r.probe(context.Background(), c)
			r.recordRemote(c.Revision, result)
			if result != "reachable" {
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
