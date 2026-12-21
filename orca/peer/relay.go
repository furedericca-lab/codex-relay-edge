// Package main implements the local end of the public zstd-r1 protocol.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
)

const version = "0.2.5"
const codec = "zstd-r1"
const bodyLimit = 16 << 20
const window = 96 << 10
const minPrefix = 16 << 10
const maxCacheReq = 2 << 20
const localAddr = "127.0.0.1:8792"

var keyRE = regexp.MustCompile("^[a-zA-Z0-9_-]{32,128}$")
var pathRE = regexp.MustCompile("^[A-Za-z0-9._~:-]+$")
var sessionRE = regexp.MustCompile("^[A-Za-z0-9._:-]{1,128}$")
var errBad = errors.New("invalid configuration")
var errPolicyChanged = errors.New("relay policy changed before dispatch")

type Config struct {
	Remote   string `json:"remote"`
	Key      string `json:"key"`
	Revision int    `json:"revision"`
}

func (c Config) valid() bool {
	u, e := url.Parse(c.Remote)
	return e == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && u.EscapedPath() == "/v1/compress" && (validKey(c.Key) || configuredKey(c.Key)) && c.Revision > 0
}
func pathOK(u *url.URL) bool {
	if u.IsAbs() || u.Host != "" || u.Fragment != "" || len(u.EscapedPath()) > 8192 || len(u.RawQuery) > 8192 || !strings.HasPrefix(u.EscapedPath(), "/v1/compress/") {
		return false
	}
	for _, p := range strings.Split(strings.TrimPrefix(u.EscapedPath(), "/v1/compress/"), "/") {
		if !pathRE.MatchString(p) || p == "." || p == ".." {
			return false
		}
	}
	return true
}
func digest(b []byte) string { d := sha256.Sum256(b); return hex.EncodeToString(d[:]) }
func tail(b []byte) []byte {
	if len(b) > window {
		return b[len(b)-window:]
	}
	return b
}
func dictionary(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	return append([]byte{0}, tail(b)...)
}
func allowed(n string, response bool) bool {
	n = strings.ToLower(n)
	if strings.HasPrefix(n, "x-codex-") {
		return true
	}
	if response {
		return strings.HasPrefix(n, "x-ratelimit-") || strings.Contains("|content-type|content-language|content-disposition|retry-after|x-request-id|request-id|openai-processing-ms|openai-model|www-authenticate|x-models-etag|x-reasoning-included|", "|"+n+"|")
	}
	return strings.Contains("|accept|content-type|authorization|user-agent|openai-beta|openai-organization|openai-project|last-event-id|session-id|thread-id|session_id|conversation_id|x-decision-session|x-request-id|x-openai-actor-authorization|x-api-key|x-goog-api-key|anthropic-version|anthropic-beta|", "|"+n+"|")
}
func copyHeaders(dst, src http.Header, response bool) {
	for k, v := range src {
		if allowed(k, response) {
			dst[k] = append([]string(nil), v...)
		}
	}
}
func one(h http.Header, n string) string {
	v := h.Values(n)
	if len(v) == 1 {
		return v[0]
	}
	return ""
}
func scope(h http.Header, method, path string) string {
	if one(h, "Authorization") == "" && one(h, "X-Api-Key") == "" && one(h, "X-Goog-Api-Key") == "" {
		return ""
	}
	modern := len(h.Values("session-id"))+len(h.Values("thread-id"))+len(h.Values("x-codex-turn-metadata")) > 0
	if modern {
		for n, l := range map[string]string{"session-id": "session_id", "thread-id": "conversation_id"} {
			v := one(h, n)
			if !sessionRE.MatchString(v) || (len(h.Values(l)) > 0 && one(h, l) != v) {
				return ""
			}
		}
	}
	var keys []string
	for k, v := range h {
		n := strings.ToLower(k)
		if strings.HasPrefix(n, "x-codex-") || strings.Contains("|authorization|x-openai-actor-authorization|x-api-key|x-goog-api-key|openai-project|openai-organization|x-decision-session|session_id|conversation_id|session-id|thread-id|", "|"+n+"|") {
			if len(v) != 1 {
				return ""
			}
			if !(modern && n == "x-codex-turn-metadata") {
				keys = append(keys, n)
			}
		}
	}
	sort.Strings(keys)
	x := sha256.New()
	put := func(s string) {
		var p [8]byte
		binary.BigEndian.PutUint64(p[:], uint64(len(s)))
		x.Write(p[:])
		io.WriteString(x, s)
	}
	put(method)
	put(path)
	for _, n := range keys {
		put(n)
		put(one(h, n))
	}
	return hex.EncodeToString(x.Sum(nil))
}

type history struct {
	scope, side, id string
	data            []byte
	at              time.Time
}
type cache struct {
	sync.Mutex
	entries []history
	total   int
}

func (c *cache) get(sc, side string) history {
	if sc == "" {
		return history{}
	}
	c.Lock()
	defer c.Unlock()
	for i := len(c.entries) - 1; i >= 0; i-- {
		e := c.entries[i]
		if e.scope == sc && e.side == side && time.Since(e.at) < 20*time.Minute {
			return e
		}
	}
	return history{}
}
func (c *cache) put(sc, side string, b []byte) {
	if sc == "" || len(b) == 0 || (side == "up" && (len(b) < minPrefix || len(b) > maxCacheReq)) {
		return
	}
	b = append([]byte(nil), b...)
	c.Lock()
	defer c.Unlock()
	keep := c.entries[:0]
	c.total = 0
	for _, e := range c.entries {
		if time.Since(e.at) < 20*time.Minute && (e.scope != sc || e.side != side) {
			keep = append(keep, e)
			c.total += len(e.data)
		}
	}
	c.entries = keep
	for len(c.entries) >= 32 || c.total+len(b) > 24<<20 {
		e := c.entries[0]
		c.total -= len(e.data)
		c.entries[0] = history{}
		c.entries = c.entries[1:]
	}
	c.entries = append(c.entries, history{sc, side, digest(b), b, time.Now()})
	c.total += len(b)
}
func prefix(a, b []byte) int {
	n := min(len(a), len(b))
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	return i
}

type Relay struct {
	lanes   lanePool
	gateway *gateway
	mu      sync.RWMutex
	cfg     Config
	client  *http.Client
	hist    *cache
	stats   *Stats
	encoder *zstd.Encoder
	limit   chan struct{}
}

func newRelay(c Config, client *http.Client) (*Relay, error) {
	if !c.valid() {
		return nil, errBad
	}
	return makeRelay(c, client)
}

func makeRelay(c Config, client *http.Client) (*Relay, error) {
	if client == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.DisableCompression = true
		t.ResponseHeaderTimeout = 2 * time.Minute
		t.MaxIdleConnsPerHost = 16
		client = &http.Client{Transport: t}
	}
	copied := *client
	copied.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	enc, e := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(3)), zstd.WithWindowSize(1<<20), zstd.WithEncoderCRC(true))
	if e != nil {
		return nil, e
	}
	return &Relay{cfg: c, client: &copied, hist: &cache{}, stats: newStats(), encoder: enc, limit: make(chan struct{}, 32)}, nil
}
func (r *Relay) configure(c Config) error {
	if !c.valid() {
		return errBad
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if c.Revision <= r.cfg.Revision {
		return errBad
	}
	r.cfg = c
	r.hist = &cache{}
	r.stats.resetRemote()
	return nil
}
func (r *Relay) snapshot() (Config, *cache) { r.mu.RLock(); defer r.mu.RUnlock(); return r.cfg, r.hist }
func (r *Relay) probe(ctx context.Context, c Config) string {
	c, _, problem := r.enrollment().forDispatch(ctx, c)
	if problem != "" {
		return problem
	}
	if !validKey(c.Key) {
		return "missing_pair_key"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, "HEAD", c.Remote+"/models", nil)
	if e != nil {
		return "invalid_endpoint"
	}
	req.Header.Set("X-Relay-Key", c.Key)
	req.Header.Set("X-Relay-Codec", codec)
	req.Header.Set("X-Relay-Probe", "GET")
	req.Header.Set("X-Relay-Id", digest(nil))
	req.Header.Set("Accept-Encoding", "identity")
	res, e := r.pairDo(req, c)
	if e != nil {
		if errors.Is(e, errInner) {
			return "inner_auth_failed"
		}
		return "offline"
	}
	defer res.Body.Close()
	if res.StatusCode == 401 || res.StatusCode == 403 {
		return "pair_auth_failed"
	}
	hit := one(res.Header, "X-Relay-Hit")
	if res.StatusCode == 204 && one(res.Header, "X-Relay-Codec") == codec && (hit == "0" || hit == "1") {
		return "reachable"
	}
	return "incompatible"
}
func (r *Relay) recordRemote(rev int, s string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if rev == r.cfg.Revision {
		r.stats.setRemote(s)
	}
}
func fail(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	io.WriteString(w, `{"error":{"code":"`+code+`"}}`)
}
func (r *Relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Host != localAddr || req.Header.Get("Origin") != "" || req.Header.Get("Sec-Fetch-Site") != "" || req.Header.Get("Upgrade") != "" || !pathOK(req.URL) {
		fail(w, 403, "LOCAL_ROUTE_DENIED")
		return
	}
	switch req.Method {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD":
	default:
		fail(w, 405, "LOCAL_HTTP_ONLY")
		return
	}
	if req.Header.Get("Content-Encoding") != "" {
		fail(w, 415, "LOCAL_UNSUPPORTED_ENCODING")
		return
	}
	select {
	case r.limit <- struct{}{}:
		defer func() { <-r.limit }()
	default:
		fail(w, 503, "LOCAL_BUSY")
		return
	}
	base, hist := r.snapshot()
	plain, e := io.ReadAll(http.MaxBytesReader(w, req.Body, bodyLimit))
	if e != nil {
		fail(w, 413, "LOCAL_BODY_LIMIT")
		return
	}
	directRequested := r.gateway != nil && r.gateway.direct.Load()
	suffix := strings.TrimPrefix(req.URL.RequestURI(), "/v1/compress")
	var sc, payloadID string
	var old, prev history
	var off int
	var packed []byte
	prepare := func() {
		sc = scope(req.Header, req.Method, req.URL.RequestURI())
		old, prev = hist.get(sc, "up"), hist.get(sc, "down")
		off = prefix(plain, old.data)
		if off < minPrefix {
			off = 0
		}
		if len(plain) > 0 {
			payloadID = digest(plain)
		}
		if off < len(plain) {
			packed = r.encoder.EncodeAll(plain[off:], nil)
		}
	}
	if !directRequested {
		prepare()
	}
	// Verify after the potentially long local body read and, for clear relay
	// traffic, after compression. No model bytes are included in this lookup.
	authority := r.enrollment()
	c, policy, problem := authority.forDispatch(req.Context(), base)
	if problem != "" {
		r.noteInner(c, "failed")
		fail(w, 428, strings.ToUpper(problem))
		return
	}
	direct := directRequested && !isEnrollment(c.Key) && policy != "standard" && policy != "forward-secret"
	if directRequested && !direct {
		prepare()
	}
	id := r.stats.begin(direct)
	outcome := "error"
	reason := "request_failed"
	defer func() {
		if req.Context().Err() != nil {
			outcome = "cancelled"
			reason = ""
		}
		r.stats.end(id, outcome, reason)
	}()
	r.stats.raw(int64(len(plain)))
	if direct {
		if policy == "off" && !authority.stillOff(base) {
			reason = "pair_policy_changed"
			r.noteInner(c, "failed")
			fail(w, 428, "PAIR_POLICY_CHANGED")
			return
		}
		label := "legacy"
		if policy == "off" {
			label = "off"
		}
		r.noteInner(c, label)
		outcome, reason = r.forwardPlain(w, req, strings.TrimSuffix(c.Remote, "/compress")+suffix, plain, id)
		return
	}
	if c.Key == "" {
		reason = "missing_pair_key"
		fail(w, 503, "MISSING_PAIR_KEY")
		return
	}
	target := c.Remote + suffix
	send := func(n int, packed []byte) (*http.Response, error) {
		up, e := http.NewRequestWithContext(req.Context(), req.Method, target, bytes.NewReader(packed))
		if e != nil {
			return nil, e
		}
		copyHeaders(up.Header, req.Header, false)
		up.Header.Set("Accept-Encoding", "identity")
		up.Header.Set("X-Relay-Key", c.Key)
		up.Header.Set("X-Relay-Codec", codec)
		if payloadID != "" {
			up.Header.Set("X-Relay-Id", payloadID)
			if m := req.Header.Get("Content-Type"); m != "" {
				up.Header.Set("X-Relay-Content-Type", m)
			}
			up.Header.Set("Content-Type", "application/zstd")
		}
		if n > 0 {
			up.Header.Set("X-Relay-Base", old.id)
			up.Header.Set("X-Relay-Prefix", itoa(n))
		}
		if prev.id != "" {
			up.Header.Set("X-Relay-Dict", prev.id)
		}
		if policy == "off" && !authority.stillOff(base) {
			return nil, errPolicyChanged
		}
		r.stats.bytes(true, len(packed))
		return r.pairDo(up, c)
	}
	res, e := send(off, packed)
	if errors.Is(e, errPolicyChanged) {
		reason = "pair_policy_changed"
		r.noteInner(c, "failed")
		fail(w, 428, "PAIR_POLICY_CHANGED")
		return
	}
	if e != nil {
		reason = "peer_unreachable"
		r.recordRemote(c.Revision, "offline")
		fail(w, 502, "PEER_UNREACHABLE")
		return
	}
	// Only the documented, pre-model base-cache miss can replay a POST.
	if off > 0 && res.StatusCode == 409 && one(res.Header, "X-Relay-Codec") == codec && one(res.Header, "X-Relay-Hit") == "0" {
		res.Body.Close()
		full := r.encoder.EncodeAll(plain, nil)
		again, tier, blocked := authority.forDispatch(req.Context(), base)
		if blocked != "" || tier != policy || again.Key != c.Key {
			reason = "pair_policy_changed"
			if blocked != "" {
				reason = blocked
			}
			r.noteInner(c, "failed")
			fail(w, 428, strings.ToUpper(reason))
			return
		}
		r.stats.retry(id)
		res, e = send(0, full)
		if errors.Is(e, errPolicyChanged) {
			reason = "pair_policy_changed"
			r.noteInner(c, "failed")
			fail(w, 428, "PAIR_POLICY_CHANGED")
			return
		}
		if e != nil {
			reason = "peer_unreachable"
			r.recordRemote(c.Revision, "offline")
			fail(w, 502, "PEER_UNREACHABLE")
			return
		}
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 && res.StatusCode < 400 && res.StatusCode != 304 {
		reason = "peer_redirect"
		fail(w, 502, "PEER_REDIRECT")
		return
	}
	if req.Method == "HEAD" || res.StatusCode == 204 || res.StatusCode == 205 || res.StatusCode == 304 {
		copyHeaders(w.Header(), res.Header, true)
		w.WriteHeader(res.StatusCode)
		if res.StatusCode < 400 {
			outcome = "complete"
			reason = ""
		} else {
			reason = "peer_http_error"
		}
		return
	}
	if one(res.Header, "X-Relay-Codec") != codec || one(res.Header, "Content-Type") != "application/zstd" {
		reason = "peer_protocol"
		code := 502
		if res.StatusCode == 401 || res.StatusCode == 403 {
			reason = "model_or_gateway_auth_failed"
			var problem struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&problem) == nil && problem.Error.Code == "RELAY_UNAUTHORIZED" {
				reason = "pair_auth_failed"
				r.recordRemote(c.Revision, reason)
			}
			code = res.StatusCode
		} else if res.StatusCode >= 400 {
			code = res.StatusCode
		}
		fail(w, code, strings.ToUpper(reason))
		return
	}
	r.recordRemote(c.Revision, "reachable")
	hist.put(sc, "up", plain)
	d := dictionary(plain)
	if v := one(res.Header, "X-Relay-Dict"); v != "" {
		if v != prev.id {
			reason = "unknown_dictionary"
			fail(w, 502, "UNKNOWN_DICTIONARY")
			return
		}
		d = dictionary(prev.data)
	}
	opt := []zstd.DOption{zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(8 << 20), zstd.WithDecoderMaxMemory(32 << 20), zstd.WithDecodeBuffersBelow(0)}
	if len(d) > 0 {
		opt = append(opt, zstd.WithDecoderDictRaw(0, d))
	}
	count := &countReader{r: res.Body, stats: r.stats}
	single := newFrameReader(count)
	dec, e := zstd.NewReader(single, opt...)
	if e != nil {
		reason = "invalid_frame"
		fail(w, 502, "INVALID_FRAME")
		return
	}
	defer dec.Close()
	copyHeaders(w.Header(), res.Header, true)
	w.Header().Del("Content-Type")
	media := one(res.Header, "X-Relay-Content-Type")
	if media != "" {
		w.Header().Set("Content-Type", media)
	}
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.WriteHeader(res.StatusCode)
	sse := strings.EqualFold(strings.TrimSpace(strings.Split(media, ";")[0]), "text/event-stream")
	writer := &flowWriter{dst: w, onText: func() { r.stats.text(id) }, observe: sse, remember: one(res.Header, "X-Relay-Remember") == "1"}
	r.stats.stream(id)
	n, e := io.CopyBuffer(writer, dec, make([]byte, 32<<10))
	r.stats.raw(n)
	if e == nil {
		e = single.verify()
	}
	if e == nil {
		e = writer.finish()
	}
	if e != nil {
		reason = "stream_interrupted"
		panic(http.ErrAbortHandler)
	}
	if writer.remember {
		hist.put(sc, "down", writer.last)
	}
	if writer.failed {
		reason = "model_stream_error"
	} else if res.StatusCode >= 400 {
		reason = "model_http_error"
	} else {
		outcome = "complete"
		reason = ""
	}
}

type countReader struct {
	r     io.Reader
	stats *Stats
}

func (c *countReader) Read(b []byte) (int, error) {
	n, e := c.r.Read(b)
	c.stats.bytes(false, n)
	return n, e
}
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	b := [24]byte{}
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
