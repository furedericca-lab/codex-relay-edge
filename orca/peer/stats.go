package main

import (
	"sync"
	"time"
)

type Event struct {
	Event string `json:"event"`
	ID    int64  `json:"id,omitempty"`
	At    int64  `json:"at"`
	Ms    int64  `json:"ms,omitempty"`
	Code  string `json:"code,omitempty"`
}
type live struct {
	since     time.Time
	streaming bool
}
type State struct {
	PairPolicy      string   `json:"pairPolicy,omitempty"`
	CanBootstrap    bool     `json:"canBootstrap,omitempty"`
	PairNeedsEnable bool     `json:"pairNeedsEnable,omitempty"`
	Inner           string   `json:"inner,omitempty"`
	Supervised      bool     `json:"supervised,omitempty"`
	Mode            string   `json:"mode,omitempty"`
	Endpoint        string   `json:"endpoint,omitempty"`
	HasKey          bool     `json:"hasKey,omitempty"`
	Savings         *float64 `json:"savings,omitempty"`
	Raw             int64    `json:"raw"`
	Direct          int64    `json:"direct"`
	Status          string   `json:"status"`
	Instance        string   `json:"instance,omitempty"`
	Version         string   `json:"version,omitempty"`
	Revision        int      `json:"revision,omitempty"`
	Remote          string   `json:"remote"`
	LastError       string   `json:"lastError,omitempty"`
	Waiting         int      `json:"waiting"`
	Streaming       int      `json:"streaming"`
	Total           int64    `json:"total"`
	Retry           int64    `json:"retry"`
	Up              int64    `json:"up"`
	Down            int64    `json:"down"`
	Events          []Event  `json:"events"`
}
type Stats struct {
	sync.Mutex
	cur map[int64]live
	s   State
}

func newStats() *Stats {
	x := &Stats{cur: map[int64]live{}, s: State{Remote: "untested", Status: "running", Version: version, Events: []Event{}}}
	x.event("running", 0, 0, "")
	return x
}
func (x *Stats) event(k string, id, ms int64, code string) {
	if !safeLabel(k) {
		return
	}
	x.s.Events = append(x.s.Events, Event{k, id, time.Now().UnixMilli(), ms, code})
	if len(x.s.Events) > 48 {
		x.s.Events = append([]Event(nil), x.s.Events[len(x.s.Events)-48:]...)
	}
}
func (x *Stats) begin(direct bool) int64 {
	x.Lock()
	defer x.Unlock()
	x.s.Total++
	if direct {
		x.s.Direct++
	}
	id := x.s.Total
	x.s.Waiting++
	x.cur[id] = live{time.Now(), false}
	x.event("started", id, 0, "")
	return id
}
func (x *Stats) stream(id int64) {
	x.Lock()
	defer x.Unlock()
	v := x.cur[id]
	if !v.streaming {
		x.s.Waiting--
		x.s.Streaming++
		v.streaming = true
		x.cur[id] = v
	}
}
func (x *Stats) text(id int64) {
	x.Lock()
	defer x.Unlock()
	x.event("first_text", id, time.Since(x.cur[id].since).Milliseconds(), "")
}
func (x *Stats) retry(id int64) {
	x.Lock()
	defer x.Unlock()
	x.s.Retry++
	x.event("retry", id, time.Since(x.cur[id].since).Milliseconds(), "base_miss")
}
func (x *Stats) end(id int64, k, why string) {
	x.Lock()
	defer x.Unlock()
	v := x.cur[id]
	if v.streaming {
		x.s.Streaming--
	} else {
		x.s.Waiting--
	}
	delete(x.cur, id)
	// Publish only settled totals: in-flight stream bytes arrive before raw size.
	if len(x.cur) == 0 && x.s.Raw > 0 {
		pct := 100 * float64(x.s.Raw-x.s.Up-x.s.Down) / float64(x.s.Raw)
		x.s.Savings = &pct
	}
	if k == "complete" {
		k = "completed"
	}
	if k == "error" {
		x.s.LastError = why
	}
	x.event(k, id, time.Since(v.since).Milliseconds(), why)
}
func (x *Stats) resetRemote()       { x.Lock(); defer x.Unlock(); x.s.Remote = "untested"; x.s.Inner = "" }
func (x *Stats) setRemote(s string) { x.Lock(); defer x.Unlock(); x.s.Remote = s }
func (x *Stats) raw(n int64) {
	x.Lock()
	defer x.Unlock()
	x.s.Raw += n
}
func (x *Stats) bytes(up bool, n int) {
	x.Lock()
	defer x.Unlock()
	if up {
		x.s.Up += int64(n)
	} else {
		x.s.Down += int64(n)
	}
}
func (x *Stats) view(rev int, instance string) State {
	x.Lock()
	defer x.Unlock()
	s := x.s
	s.Revision = rev
	s.Instance = instance
	s.Events = append([]Event(nil), s.Events...)
	return s
}
