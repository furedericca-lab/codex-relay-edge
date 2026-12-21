package main

// Binary v1 reduces the repeated HTTP metadata inside an authenticated H record.
// Codes are immutable public constants. No adaptive or cross-message compression is
// applied to header values, API keys, session ids or arbitrary text.
import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"
)

var metaMethods = []string{"", "POST", "GET", "HEAD", "PUT", "PATCH", "DELETE"}
var metaPaths = []string{"", "/v1/compress/responses", "/v1/compress/models", "/v1/compress/chat/completions"}
var metaNames = []string{"", "authorization", "x-relay-id", "x-relay-base", "x-relay-dict", "x-relay-prefix", "user-agent", "content-type", "x-relay-content-type", "x-request-id", "accept", "x-relay-edge", "x-relay-codec", "x-relay-hit", "x-relay-probe", "x-relay-remember", "cache-control", "x-accel-buffering", "x-decision-session", "openai-beta", "openai-organization", "openai-project"}

const metaTag = byte(0xe1)

func putStr(d []byte, v string) ([]byte, error) {
	if len(v) > 32767 || !utf8.ValidString(v) {
		return nil, errInner
	}
	return append(binary.BigEndian.AppendUint16(d, uint16(len(v))), v...), nil
}
func putSymbol(d []byte, table []string, s string) ([]byte, error) {
	if i := slices.Index(table, s); i >= 0 {
		return append(d, byte(i)), nil
	}
	return putStr(append(d, 255), s)
}
func hb(b []byte) (string, bool) {
	if len(b) != 32 {
		return "", false
	}
	return base64.RawURLEncoding.EncodeToString(b), true
}
func digestHeader(n int) bool { return n >= 2 && n <= 4 }
func encodeMeta(m packetMeta) ([]byte, error) {
	if (m.Reply == "") != (m.Issued == 0) || (m.Reply == "") != (m.Admission == "") || (m.Reply == "") != (m.ResponsePSK == "") || m.Status < 0 || m.Status > 599 || len(m.Headers) > 96 {
		return nil, errInner
	}
	out := make([]byte, 1, 256)
	out[0] = metaTag
	var e error
	out, e = putSymbol(out, metaMethods, m.Method)
	if e != nil {
		return nil, e
	}
	out, e = putSymbol(out, metaPaths, m.Path)
	if e != nil {
		return nil, e
	}
	out = binary.BigEndian.AppendUint16(out, uint16(m.Status))
	bits, names := uint16(0), make([]string, 0, len(m.Headers))
	for name, v := range m.Headers {
		if strings.HasPrefix(name, ":") {
			i := slices.IndexFunc(publicFields[:], func(f struct{ wire, name, value string }) bool { return f.wire == name })
			if i < 0 || len(v) != 0 {
				return nil, errInner
			}
			bits |= 1 << i
			continue
		}
		names = append(names, name)
	}
	out = binary.BigEndian.AppendUint16(out, bits)
	out = append(out, byte(len(names)))
	slices.Sort(names)
	for _, k := range names {
		n := strings.ToLower(k)
		id := slices.Index(metaNames, n)
		if id == 0 {
			return nil, errInner
		}
		out, e = putSymbol(out, metaNames, n)
		if e != nil {
			return nil, e
		}
		vs := m.Headers[k]
		if len(vs) < 1 || len(vs) > 16 {
			return nil, errInner
		}
		out = append(out, byte(len(vs)))
		for _, v := range vs {
			if digestHeader(id) && len(v) == 64 && strings.ToLower(v) == v {
				var h [32]byte
				if _, x := hex.Decode(h[:], []byte(v)); x == nil {
					out = append(out, 0x80)
					out = append(out, h[:]...)
					continue
				}
			}
			out, e = putStr(out, v)
			if e != nil {
				return nil, e
			}
		}
	}
	if m.Reply == "" {
		out = append(out, 0)
	} else {
		if m.Issued < 1 {
			return nil, errInner
		}
		out = append(out, 1)
		out = binary.BigEndian.AppendUint64(out, uint64(m.Issued))
		out, e = putStr(out, m.Admission)
		if e != nil {
			return nil, e
		}
		for _, s := range []string{m.Reply, m.ResponsePSK} {
			b, x := base64.RawURLEncoding.Strict().DecodeString(s)
			if x != nil || len(b) != 32 {
				return nil, errInner
			}
			out = append(out, b...)
		}
	}
	if len(out) >= limitRecord {
		return nil, errInner
	}
	return out, nil
}

type metaReader struct {
	b   []byte
	bad bool
}

func (r *metaReader) take(n int) []byte {
	if n > len(r.b) || r.bad {
		r.bad = true
		return nil
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}
func (r *metaReader) bt() byte {
	v := r.take(1)
	if r.bad {
		return 0
	}
	return v[0]
}
func (r *metaReader) word() int {
	v := r.take(2)
	if r.bad {
		return 0
	}
	return int(binary.BigEndian.Uint16(v))
}
func (r *metaReader) str() string {
	n := r.word()
	if n > 32767 {
		r.bad = true
		return ""
	}
	v := r.take(n)
	if !utf8.Valid(v) {
		r.bad = true
	}
	return string(v)
}
func (r *metaReader) symbol(t []string) string {
	i := r.bt()
	if i == 255 {
		return r.str()
	}
	if int(i) >= len(t) {
		r.bad = true
		return ""
	}
	return t[i]
}
func decodeMeta(b []byte) (packetMeta, error) {
	var m packetMeta
	if len(b) >= limitRecord || len(b) == 0 || b[0] != metaTag {
		return m, errInner
	}
	r := metaReader{b: b[1:]}
	m.Method = r.symbol(metaMethods)
	m.Path = r.symbol(metaPaths)
	m.Status = r.word()
	bits := r.word()
	if bits>>len(publicFields) != 0 || m.Status > 599 {
		return m, errInner
	}
	m.Headers = make(http.Header)
	for i, f := range publicFields {
		if bits&(1<<i) != 0 {
			m.Headers[f.wire] = []string{}
		}
	}
	n := int(r.bt())
	if n+len(m.Headers) > 96 {
		return m, errInner
	}
	for range n {
		k := r.symbol(metaNames)
		id := slices.Index(metaNames, k)
		if k == "" || strings.HasPrefix(k, ":") || len(k) > 128 || k != strings.ToLower(k) {
			return m, errInner
		}
		if _, exists := m.Headers[k]; exists {
			return m, errInner
		}
		vs := int(r.bt())
		if vs == 0 || vs > 16 {
			return m, errInner
		}
		v := make([]string, 0, vs)
		for range vs {
			if bytes.HasPrefix(r.b, []byte{0x80}) {
				if !digestHeader(id) {
					return m, errInner
				}
				r.bt()
				x := r.take(32)
				v = append(v, hex.EncodeToString(x))
			} else {
				v = append(v, r.str())
			}
			if r.bad {
				return m, errInner
			}
		}
		m.Headers[k] = v
	}
	switch r.bt() {
	case 0:
	case 1:
		ts := r.take(8)
		if r.bad {
			return m, errInner
		}
		m.Issued = int64(binary.BigEndian.Uint64(ts))
		if m.Issued <= 0 {
			return m, errInner
		}
		m.Admission = r.str()
		var ok bool
		m.Reply, ok = hb(r.take(32))
		if !ok {
			return m, errInner
		}
		m.ResponsePSK, ok = hb(r.take(32))
		if !ok {
			return m, errInner
		}
	default:
		return m, errInner
	}
	if r.bad || len(r.b) != 0 {
		return m, errInner
	}
	return m, nil
}
