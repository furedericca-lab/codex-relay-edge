package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// Accept exactly one normal, checksummed zstd frame. Go's generic reader also
// accepts concatenated frames and a missing final frame on empty input; r1 does not.
type frameReader struct {
	r         *bufio.Reader
	buf       []byte
	remaining int
	stage     int
	last      bool
	verified  bool
	err       error
}

func newFrameReader(r io.Reader) *frameReader { return &frameReader{r: bufio.NewReaderSize(r, 32<<10)} }

var errFrame = errors.New("incomplete or invalid zstd-r1 frame")

func (f *frameReader) fixed(n int) ([]byte, error) {
	b := make([]byte, n)
	_, e := io.ReadFull(f.r, b)
	if e != nil {
		return nil, errFrame
	}
	return b, nil
}
func (f *frameReader) next() error {
	switch f.stage {
	case 0:
		h, e := f.fixed(5)
		if e != nil {
			return e
		}
		if !bytes.Equal(h[:4], []byte{0x28, 0xb5, 0x2f, 0xfd}) || h[4]&0x18 != 0 || h[4]&4 == 0 {
			return errFrame
		}
		desc := h[4]
		single := desc&32 != 0
		n := []int{0, 1, 2, 4}[desc&3] + []int{0, 2, 4, 8}[desc>>6]
		if !single {
			n++
		} else if desc>>6 == 0 {
			n++
		}
		extra, e := f.fixed(n)
		if e != nil {
			return e
		}
		f.buf = append(h, extra...)
		f.stage = 1
	case 1:
		h, e := f.fixed(3)
		if e != nil {
			return e
		}
		v := int(h[0]) | int(h[1])<<8 | int(h[2])<<16
		kind := (v >> 1) & 3
		n := v >> 3
		if kind == 3 || n > 128<<10 {
			return errFrame
		}
		if kind == 1 {
			n = 1
		}
		f.last = v&1 != 0
		f.remaining = n
		f.buf = h
		if f.last {
			f.stage = 2
		}
	case 2:
		b, e := f.fixed(4)
		if e != nil {
			return e
		}
		f.buf = b
		f.stage = 3
	case 3:
		return io.EOF
	}
	return nil
}
func (f *frameReader) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	for {
		if len(f.buf) > 0 {
			n := copy(b, f.buf)
			f.buf = f.buf[n:]
			return n, nil
		}
		if f.remaining > 0 {
			n, e := f.r.Read(b[:min(f.remaining, len(b))])
			f.remaining -= n
			if e != nil && f.remaining > 0 {
				e = errFrame
			}
			return n, e
		}
		e := f.next()
		if e != nil {
			f.err = e
			return 0, e
		}
	}
}
func (f *frameReader) verify() error {
	if f.stage != 3 || f.remaining != 0 || len(f.buf) != 0 {
		return errFrame
	}
	_, e := f.r.ReadByte()
	if e != io.EOF {
		return errFrame
	}
	f.verified = true
	return nil
}

type flowWriter struct {
	dst                                                   http.ResponseWriter
	onText                                                func()
	failed                                                bool
	observe, remember, text, afterCR, justEnded, terminal bool
	part, hold, last                                      []byte
	line                                                  int
}

func (f *flowWriter) emit(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	n, e := f.dst.Write(b)
	if e == nil && n != len(b) {
		return io.ErrShortWrite
	}
	if e == nil {
		if fl, ok := f.dst.(http.Flusher); ok {
			fl.Flush()
		}
	}
	return e
}
func kind(b []byte) (text, terminal, failed bool) {
	var data [][]byte
	event := ""
	b = bytes.TrimPrefix(b, []byte{239, 187, 191})
	for _, s := range bytes.FieldsFunc(b, func(c rune) bool { return c == '\n' || c == '\r' }) {
		k, v, _ := bytes.Cut(s, []byte{':'})
		v = bytes.TrimPrefix(v, []byte{' '})
		switch string(k) {
		case "event":
			event = string(v)
		case "data":
			data = append(data, v)
		}
	}
	if len(data) == 0 {
		return
	}
	d := bytes.Join(data, []byte{'\n'})
	if bytes.Equal(bytes.TrimSpace(d), []byte("[DONE]")) {
		return false, true, false
	}
	var x struct {
		Type    string `json:"type"`
		Delta   string `json:"delta"`
		Choices []struct {
			Delta struct {
				Content string `json:"content"`
			} `json:"delta"`
			Finish string `json:"finish_reason"`
		} `json:"choices"`
	}
	_ = json.Unmarshal(d, &x)
	if x.Type != "" {
		event = x.Type
	}
	failed = event == "response.failed" || event == "response.incomplete" || event == "error"
	terminal = event == "response.completed" || event == "response.done"
	text = event == "response.output_text.delta" && x.Delta != ""
	for _, c := range x.Choices {
		if c.Delta.Content != "" {
			text = true
		}
		if c.Finish != "" {
			terminal = true
		}
	}
	return
}
func (f *flowWriter) dispatch() error {
	b := f.part
	f.part = nil
	t, end, failed := kind(b)
	f.failed = f.failed || failed
	if t && !f.text {
		f.text = true
		if f.onText != nil {
			f.onText()
		}
	}
	if f.terminal || end {
		f.terminal = true
		f.hold = append(f.hold, b...)
		return nil
	}
	return f.emit(b)
}
func (f *flowWriter) Write(b []byte) (int, error) {
	if f.remember {
		if len(b) > window-len(f.last) {
			f.remember = false
			f.last = nil
		} else {
			f.last = append(f.last, b...)
		}
	}
	if !f.observe {
		e := f.emit(b)
		return len(b), e
	}
	for i, c := range b {
		if f.terminal {
			if len(f.hold)+len(b[i:]) > bodyLimit {
				return i, errFrame
			}
			f.hold = append(f.hold, b[i:]...)
			return len(b), nil
		}
		if f.afterCR {
			f.afterCR = false
			if c == '\n' {
				if f.justEnded {
					if e := f.emit(b[i : i+1]); e != nil {
						return i, e
					}
				} else {
					f.part = append(f.part, c)
				}
				continue
			}
		}
		f.part = append(f.part, c)
		if len(f.part) > bodyLimit {
			return i, errFrame
		}
		f.justEnded = false
		if c == '\r' || c == '\n' {
			f.afterCR = c == '\r'
			if f.line == 0 {
				f.justEnded = true
				if e := f.dispatch(); e != nil {
					return i, e
				}
			}
			f.line = 0
		} else {
			f.line++
		}
	}
	return len(b), nil
}
func (f *flowWriter) finish() error {
	if len(f.part) > 0 {
		if e := f.dispatch(); e != nil {
			return e
		}
	}
	if f.terminal {
		return f.emit(f.hold)
	}
	return nil
}

// Only these labels are ever retained; no prompt, model event, URL, or header is stored.
func safeLabel(s string) bool {
	return strings.Contains("|started|first_text|completed|cancelled|error|running|stopping|retry|", "|"+s+"|")
}
