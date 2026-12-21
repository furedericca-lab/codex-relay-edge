// Application framing for mature RFC 9180 HPKE and the Noise Protocol Framework.
// All record encryption and cryptographic sequence numbers belong to those libraries.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"github.com/cloudflare/circl/hpke"
	"github.com/flynn/noise"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const pairPrefix = "cre2."
const ctlInfo = "codex-relay-edge/1/enrollment"
const upInfo = "codex-relay-edge/1/request"
const downInfo = "codex-relay-edge/1/response"
const limitRecord = 32768

var errInner = errors.New("inner session authentication or framing failed")
var standardSuite = hpke.NewSuite(hpke.KEM_X25519_HKDF_SHA256, hpke.KDF_HKDF_SHA256, hpke.AEAD_ChaCha20Poly1305)
var kemSuite = hpke.KEM_X25519_HKDF_SHA256.Scheme()

type packetMeta struct {
	Method      string      `json:"m,omitempty"`
	Path        string      `json:"p,omitempty"`
	Status      int         `json:"s,omitempty"`
	Headers     http.Header `json:"h"`
	Reply       string      `json:"r,omitempty"`
	Issued      int64       `json:"i,omitempty"`
	Admission   string      `json:"a,omitempty"`
	ResponsePSK string      `json:"k,omitempty"`
}

// Immutable public constants only; private values are literal and never use a dynamic dictionary.
var publicFields = [...]struct{ wire, name, value string }{
	{":0", "cache-control", "no-store, no-transform"},
	{":1", "x-accel-buffering", "no"},
	{":2", "x-relay-codec", "zstd-r1"},
	{":3", "content-type", "application/zstd"},
	{":4", "x-relay-content-type", "text/event-stream"},
	{":5", "x-relay-content-type", "application/json"},
	{":6", "x-relay-remember", "1"},
	{":7", "x-relay-hit", "0"},
	{":8", "x-relay-hit", "1"},
	{":9", "x-relay-probe", "GET"},
	{":a", "content-type", "application/json"},
	{":b", "cache-control", "no-store"},
}

func compactPublic(h http.Header) http.Header {
	for _, f := range publicFields {
		k := http.CanonicalHeaderKey(f.name)
		if v := h[k]; len(v) == 1 && v[0] == f.value {
			delete(h, k)
			h[f.wire] = []string{}
		}
	}
	return h
}
func expandPublic(h http.Header) (http.Header, bool) {
	out := make(http.Header, len(h))
	for n, vs := range h {
		if strings.HasPrefix(n, ":") {
			found := false
			for _, f := range publicFields {
				if n == f.wire && len(vs) == 0 {
					n, vs, found = f.name, []string{f.value}, true
					break
				}
			}
			if !found {
				return nil, false
			}
		}
		k := http.CanonicalHeaderKey(n)
		if _, dup := out[k]; dup {
			return nil, false
		}
		out[k] = vs
	}
	return out, true
}

type lanePool struct {
	sync.Mutex
	lanes []*innerSession
}

func (r *Relay) takeLane(c Config) *innerSession {
	r.lanes.Lock()
	defer r.lanes.Unlock()
	for len(r.lanes.lanes) > 0 {
		n := len(r.lanes.lanes) - 1
		s := r.lanes.lanes[n]
		r.lanes.lanes = r.lanes.lanes[:n]
		if s.rev == c.Revision && s.endpoint == c.Remote && s.binding == sha256.Sum256([]byte(c.Key)) && time.Since(s.born) < 45*time.Second {
			return s
		}
	}
	return nil
}
func (r *Relay) parkLane(s *innerSession, id []byte) {
	if len(id) != 16 || time.Since(s.born) >= 45*time.Second {
		return
	}
	r.lanes.Lock()
	defer r.lanes.Unlock()
	if len(r.lanes.lanes) < 16 {
		s.sid = base64.RawURLEncoding.EncodeToString(id)
		r.lanes.lanes = append(r.lanes.lanes, s)
	}
}

type innerSession struct {
	born       time.Time
	rev        int
	endpoint   string
	binding    [32]byte
	mode       byte
	sid        string
	first      *packetMeta
	accept     func(io.Reader) error
	prefix     []byte
	seal, open func([]byte) ([]byte, error)
}

func binding(k string) (base, pin string) {
	returnVal, p, _ := strings.Cut(k, "~")
	return returnVal, p
}
func isEnrollment(k string) bool {
	base, pin := binding(k)
	return pin != "" || strings.HasPrefix(base, pairPrefix)
}
func validPin(v string) bool {
	b, e := base64.RawURLEncoding.Strict().DecodeString(v)
	return e == nil && len(b) == 32
}
func validKey(k string) bool {
	base, pin := binding(k)
	if strings.Contains(k, "~") && !validPin(pin) {
		return false
	}
	if !strings.HasPrefix(base, pairPrefix) {
		return keyRE.MatchString(base)
	}
	b, e := base64.RawURLEncoding.Strict().DecodeString(base[len(pairPrefix):])
	return e == nil && len(b) == 64
}
func firstSession(c Config, pin string) (*innerSession, error) {
	if !validPin(pin) {
		return nil, errInner
	}
	raw, _ := base64.RawURLEncoding.DecodeString(pin)
	pub, e := kemSuite.UnmarshalBinaryPublicKey(raw)
	if e != nil {
		return nil, errInner
	}
	tx, e := standardSuite.NewSender(pub, []byte(upInfo))
	if e != nil {
		return nil, errInner
	}
	enc, seal, e := tx.Setup(rand.Reader)
	if e != nil {
		return nil, errInner
	}
	rp, rsk, e := kemSuite.GenerateKeyPair()
	if e != nil {
		return nil, errInner
	}
	rb, e := rp.MarshalBinary()
	if e != nil {
		return nil, errInner
	}
	token := make([]byte, 32)
	if _, e = rand.Read(token); e != nil {
		return nil, e
	}
	base, _ := binding(c.Key)
	auth := "bearer." + base
	if strings.HasPrefix(base, pairPrefix) {
		return nil, errInner
	}
	s := &innerSession{born: time.Now(), rev: c.Revision, endpoint: c.Remote, binding: sha256.Sum256([]byte(c.Key)), mode: 2, prefix: enc, first: &packetMeta{Reply: base64.RawURLEncoding.EncodeToString(rb), Issued: time.Now().Unix(), Admission: auth, ResponsePSK: base64.RawURLEncoding.EncodeToString(token)}}
	s.seal = func(m []byte) ([]byte, error) { return seal.Seal(m, nil) }
	s.accept = func(in io.Reader) error {
		var key [32]byte
		if _, e := io.ReadFull(in, key[:]); e != nil {
			return errInner
		}
		recv, e := standardSuite.NewReceiver(rsk, append([]byte(downInfo), enc...))
		if e != nil {
			return errInner
		}
		ctx, e := recv.SetupPSK(key[:], token, []byte(ctlInfo))
		clear(token)
		if e != nil {
			return errInner
		}
		s.open = func(v []byte) ([]byte, error) { return ctx.Open(v, nil) }
		return nil
	}
	return s, nil
}
func (r *Relay) noteInner(c Config, s string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.cfg.Revision == c.Revision {
		r.stats.Lock()
		r.stats.s.Inner = s
		r.stats.Unlock()
	}
}
func (r *Relay) innerSession(ctx context.Context, c Config) (*innerSession, error) {
	base, _ := binding(c.Key)
	material, e := base64.RawURLEncoding.Strict().DecodeString(strings.TrimPrefix(base, pairPrefix))
	if e != nil || len(material) != 64 {
		return nil, errInner
	}
	defer clear(material)
	// Preserve the v1 admission message layout. This random prefix is public;
	// the independent Noise handshake produces its own fresh ephemeral key.
	p := make([]byte, 32)
	if _, e = rand.Read(p); e != nil {
		return nil, errInner
	}
	hs, e := noise.NewHandshakeState(noise.Config{CipherSuite: noise.NewCipherSuite(noise.DH25519, noise.CipherChaChaPoly, noise.HashSHA256), Random: rand.Reader, Pattern: noise.HandshakeNN, Initiator: true, Prologue: []byte("codex-relay-edge/inner/1"), PresharedKey: material[32:], PresharedKeyPlacement: 0})
	if e != nil {
		return nil, errInner
	}
	nm, _, _, e := hs.WriteMessage(nil, nil)
	if e != nil || len(nm) != 48 {
		return nil, errInner
	}
	hello := append(p, nm...)
	mac := hmac.New(sha256.New, material[:32])
	mac.Write([]byte(ctlInfo))
	mac.Write(hello)
	hello = append(hello, mac.Sum(nil)...)
	req, e := http.NewRequestWithContext(ctx, "POST", c.Remote+"/.inner/hello", bytes.NewReader(hello))
	if e != nil {
		return nil, errInner
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Accept-Encoding", "identity")
	// Suppress Go's default outer User-Agent; the upstream model headers are
	// still carried unmodified inside the authenticated model request.
	req.Header.Set("User-Agent", "")
	res, e := r.client.Do(req)
	if e != nil {
		return nil, errInner
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Encoding") != "" {
		return nil, errInner
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, 513))
	if e != nil || len(b) < 18 || len(b) > 512 {
		return nil, errInner
	}
	if b[0] != 3 {
		return nil, errInner
	}
	plain, a, z, e := hs.ReadMessage(nil, b[1:])
	if e != nil || a == nil || z == nil || len(plain) != 17 || plain[0] != 3 {
		return nil, errInner
	}
	defer clear(plain)
	out := innerSession{born: time.Now(), rev: c.Revision, endpoint: c.Remote, binding: sha256.Sum256([]byte(c.Key)), mode: 3, sid: base64.RawURLEncoding.EncodeToString(plain[1:])}
	out.seal = func(m []byte) ([]byte, error) { return a.Encrypt(nil, nil, m) }
	out.open = func(m []byte) ([]byte, error) { return z.Decrypt(nil, nil, m) }
	return &out, nil
}
func (s *innerSession) record(w io.Writer, k byte, v []byte) error {
	if len(v) > limitRecord {
		return errInner
	}
	p := make([]byte, len(v)+1)
	p[0] = k
	copy(p[1:], v)
	enc, e := s.seal(p)
	if e != nil {
		return errInner
	}
	var n [2]byte
	binary.BigEndian.PutUint16(n[:], uint16(len(enc)))
	if _, e = w.Write(n[:]); e == nil {
		_, e = w.Write(enc)
	}
	return e
}

type innerBody struct {
	relay   *Relay
	raw     io.ReadCloser
	reader  *bufio.Reader
	ctx     *innerSession
	pending []byte
	done    bool
}

func (b *innerBody) Close() error { return b.raw.Close() }
func (b *innerBody) record() (byte, []byte, error) {
	var bb [2]byte
	if _, e := io.ReadFull(b.reader, bb[:]); e != nil {
		return 0, nil, errInner
	}
	n := int(binary.BigEndian.Uint16(bb[:]))
	if n < 17 || n > limitRecord+17 {
		return 0, nil, errInner
	}
	buf := make([]byte, n)
	if _, e := io.ReadFull(b.reader, buf); e != nil {
		return 0, nil, errInner
	}
	p, e := b.ctx.open(buf)
	if e != nil || len(p) < 1 {
		return 0, nil, errInner
	}
	return p[0], p[1:], nil
}
func (b *innerBody) Read(p []byte) (n int, err error) {
	defer func() {
		if err != nil && err != io.EOF && b.relay != nil {
			b.relay.noteInner(Config{Revision: b.ctx.rev}, "failed")
		}
	}()

	if len(p) == 0 {
		return 0, nil
	}
	if b.done && len(b.pending) == 0 {
		return 0, io.EOF
	}
	if len(b.pending) == 0 {
		k, v, e := b.record()
		if e != nil {
			return 0, e
		}
		switch k {
		case 'D':
			if len(v) == 0 {
				return 0, errInner
			}
			b.pending = v
		case 'F', 'T':
			var ticket []byte
			if k == 'T' {
				if len(v) < 2 {
					return 0, errInner
				}
				nt := int(v[0])
				if (nt != 0 && nt != 16) || len(v) <= nt+1 {
					return 0, errInner
				}
				ticket = v[1 : 1+nt]
				b.pending = v[1+nt:]
			} else {
				if len(v) != 0 && len(v) != 16 {
					return 0, errInner
				}
				ticket = v
			}
			_, e = b.reader.ReadByte()
			if e != io.EOF {
				b.pending = nil
				return 0, errInner
			}
			b.done = true
			if b.relay != nil {
				b.relay.parkLane(b.ctx, ticket)
			}
			if len(b.pending) == 0 {
				return 0, io.EOF
			}
		default:
			return 0, errInner
		}
	}
	n = copy(p, b.pending)
	b.pending = b.pending[n:]
	return n, nil
}
func (r *Relay) pairDo(up *http.Request, c Config) (out *http.Response, err error) {
	// A configuration key must be resolved into a policy-specific credential.
	// Never send the bootstrap key, even if an alternate caller missed that gate.
	if isShared(c.Key) {
		return nil, errInner
	}
	if !isEnrollment(c.Key) {
		res, e := r.client.Do(up)
		if e == nil {
			label := "legacy"
			saved, _ := r.snapshot()
			if saved.Revision == c.Revision && saved.Remote == c.Remote {
				if mode, _ := r.enrollment().display(saved); mode == "off" {
					label = "off"
				}
			}
			r.noteInner(c, label)
		}
		return res, e
	}
	defer func() {
		if err != nil {
			r.noteInner(c, "failed")
		}
	}()
	s := r.takeLane(c)
	var e error
	if s == nil {
		_, pin := binding(c.Key)
		if pin != "" {
			s, e = firstSession(c, pin)
		} else {
			s, e = r.innerSession(up.Context(), c)
		}
	}
	if e != nil || s == nil {
		return nil, errInner
	}
	headers := up.Header.Clone()
	headers.Del("X-Relay-Key")
	headers.Del("Accept-Encoding")
	metaOut := packetMeta{Method: up.Method, Path: up.URL.RequestURI(), Headers: compactPublic(headers)}
	first := s.first != nil
	if first {
		metaOut.Reply = s.first.Reply
		metaOut.Admission = s.first.Admission
		metaOut.ResponsePSK = s.first.ResponsePSK
		metaOut.Issued = s.first.Issued
		s.first = nil
	}
	m, e := encodeMeta(metaOut)
	if e != nil {
		return nil, errInner
	}
	var data bytes.Buffer
	data.Write(s.prefix)
	s.prefix = nil
	if up.Body != nil {
		defer up.Body.Close()
	}
	// The typed Q record authenticates the entire request *and its end* in one
	// seal for a known-length small body. A truncated Q is never an application request.
	empty := up.Body == nil || up.Body == http.NoBody
	if len(m)+2 <= limitRecord && (empty || up.ContentLength > 0 && up.ContentLength <= int64(limitRecord-len(m)-2)) {
		q := binary.BigEndian.AppendUint16(make([]byte, 0, 2+len(m)+int(min(max(0, up.ContentLength), limitRecord))), uint16(len(m)))
		q = append(q, m...)
		if !empty {
			body, x := io.ReadAll(io.LimitReader(up.Body, up.ContentLength+1))
			if x != nil || int64(len(body)) != up.ContentLength {
				return nil, errInner
			}
			q = append(q, body...)
		}
		if e = s.record(&data, 'Q', q); e != nil {
			return nil, e
		}
	} else {
		if e = s.record(&data, 'H', m); e != nil {
			return nil, e
		}
		if !empty {
			var scratch [limitRecord]byte
			for {
				n, x := up.Body.Read(scratch[:])
				if n > 0 {
					if e = s.record(&data, 'D', scratch[:n]); e != nil {
						return nil, e
					}
				}
				if x == io.EOF {
					break
				}
				if x != nil {
					return nil, x
				}
			}
		}
		if e = s.record(&data, 'F', nil); e != nil {
			return nil, e
		}
	}
	route := "/.inner/data"
	if first {
		route = "/.inner/first"
	}
	// The stock host makes two stdio callbacks for a nonempty HTTP body (including EOF).
	// A short, already-authenticated complete record can use an opaque header on a resumed lane.
	// Cap this representation below 400 bytes and use an ordinary body for everything larger.
	var outerBody io.Reader = bytes.NewReader(data.Bytes())
	inline := !first && empty && data.Len() <= 288
	if inline {
		outerBody = nil
	}
	outer, e := http.NewRequestWithContext(up.Context(), "POST", c.Remote+route, outerBody)
	if e != nil {
		return nil, errInner
	}
	if inline {
		outer.Header.Set("X-Cre-Frame", base64.RawURLEncoding.EncodeToString(data.Bytes()))
	} else {
		outer.Header.Set("Content-Type", "application/octet-stream")
	}
	outer.Header.Set("Accept-Encoding", "identity")
	outer.Header.Set("User-Agent", "")
	if !first {
		outer.Header.Set("X-Cre-Session", s.sid)
	}
	res, e := r.client.Do(outer)
	if e != nil {
		return nil, errInner
	}
	ok := false
	defer func() {
		if !ok {
			res.Body.Close()
		}
	}()
	if res.StatusCode != 200 || res.Header.Get("Content-Encoding") != "" {
		return nil, errInner
	}
	b := &innerBody{relay: r, raw: res.Body, reader: bufio.NewReader(res.Body), ctx: s}
	if s.accept != nil {
		if e = s.accept(b.reader); e != nil {
			return nil, errInner
		}
		s.accept = nil
	}
	k, v, e := b.record()
	if e != nil || k != 'H' {
		return nil, errInner
	}
	meta, metaErr := decodeMeta(v)
	if metaErr != nil || meta.Status < 200 || meta.Status > 599 || meta.Method != "" || meta.Path != "" {
		return nil, errInner
	}
	res.StatusCode = meta.Status
	var valid bool
	res.Header, valid = expandPublic(meta.Headers)
	if !valid {
		return nil, errInner
	}
	res.Body = b
	res.ContentLength = -1
	res.Request = up
	// Probes/bodyless responses must authenticate FIN before reporting readiness.
	if up.Method == "HEAD" || meta.Status == 204 || meta.Status == 205 || meta.Status == 304 {
		var one [1]byte
		if n, e := b.Read(one[:]); n != 0 || e != io.EOF {
			return nil, errInner
		}
	}
	ok = true
	if s.mode == 2 {
		r.noteInner(c, "standard")
	} else {
		r.noteInner(c, "forward")
	}
	return res, nil
}
