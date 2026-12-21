package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"time"
)

type Command struct {
	Instance string `json:"instance,omitempty"`
	Gateway  bool   `json:"gateway,omitempty"`
	Op       string `json:"op"`
	Config   Config `json:"config,omitempty"`
}
type Answer struct {
	OK    bool   `json:"ok"`
	Code  string `json:"code,omitempty"`
	State *State `json:"state,omitempty"`
	Probe string `json:"probe,omitempty"`
}

func bad(s string) Answer { return Answer{Code: s} }
func view(r *Relay, nonce string) Answer {
	c, _ := r.snapshot()
	s := r.stats.view(c.Revision, nonce)
	if r.gateway != nil {
		s.Mode = r.gateway.mode()
		s.Supervised = r.gateway.supervised
		s.Endpoint = c.Remote
		s.HasKey = c.Key != ""
		if keyRE.MatchString(c.Key) && r.gateway.enroll != nil {
			prior, err := r.gateway.enroll.disk(c)
			s.CanBootstrap = err == nil && prior.Pin == ""
		}
		s.PairPolicy, s.PairNeedsEnable = r.gateway.enroll.display(c)
	}
	return Answer{OK: true, State: &s}
}
func getCmd(r io.Reader) (Command, error) {
	var m Command
	d := json.NewDecoder(io.LimitReader(r, 8192))
	d.DisallowUnknownFields()
	e := d.Decode(&m)
	return m, e
}
func main() {
	args := os.Args[1:]
	if len(args) == 1 && args[0] == "gateway" {
		os.Exit(runGateway("", true))
	}
	if len(args) > 0 && args[0] == "run" {
		os.Exit(runCLI(args[1:]))
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		os.Stdout.WriteString(cliUsage)
		return
	}
	if len(args) == 1 && args[0] == "session-serve" {
		os.Exit(sessionServe())
	}
	if len(args) == 1 && args[0] == "serve" {
		os.Exit(serve())
	}
	if len(args) == 1 && args[0] == "--version" {
		os.Stdout.WriteString(version + "\n")
		return
	}
	var m Command
	var e error
	if len(args) == 1 && args[0] == "stop" {
		m.Op = "stop"
	} else if len(args) == 1 && args[0] == "control" {
		m, e = getCmd(os.Stdin)
	} else {
		os.Exit(2)
	}
	a := bad("invalid_command")
	if e == nil {
		a = control(m)
	}
	_ = json.NewEncoder(os.Stdout).Encode(a)
	if !a.OK {
		os.Exit(1)
	}
}
func localHTTPServer(r *Relay) *http.Server {
	return &http.Server{Handler: r, ReadHeaderTimeout: 8 * time.Second, ReadTimeout: 2 * time.Minute, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 64 << 10}
}
func serve() int {
	if !independent() {
		return 3
	}
	m, e := getCmd(os.Stdin)
	_ = os.Stdin.Close()
	if e == nil && m.Op == "start" && m.Gateway {
		return runGateway(m.Config.Remote, false)
	}
	if e != nil || m.Op != "start" || !m.Config.valid() {
		return 2
	}
	r, e := newRelay(m.Config, nil)
	if e != nil {
		return 2
	}
	return serveRelay(r)
}
func serveRelay(r *Relay) int {
	httpL, e := net.Listen("tcp4", localAddr)
	if e != nil {
		return 4
	}
	defer httpL.Close()
	ctl, e := listenControl()
	if e != nil {
		return 5
	}
	defer ctl.Close()
	var buf [16]byte
	if _, e = rand.Read(buf[:]); e != nil {
		return 2
	}
	nonce := hex.EncodeToString(buf[:])
	stop := make(chan struct{}, 1)
	refreshDone := make(chan struct{})
	defer close(refreshDone)
	if r.enrollment() != nil {
		go r.watchPolicy(refreshDone)
	}
	h := localHTTPServer(r)
	done := make(chan struct{})
	go func() { _ = h.Serve(httpL); close(done) }()
	go func() {
		for {
			conn, err := ctl.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(18 * time.Second))
				m, e := getCmd(conn)
				if e != nil {
					return
				}
				if m.Op != "status" && m.Instance != nonce {
					_ = json.NewEncoder(conn).Encode(bad("instance_changed"))
					return
				}
				a := bad("unknown_operation")
				switch m.Op {
				case "status", "start":
					a = view(r, nonce)
				case "probe":
					c, _ := r.snapshot()
					s := r.probe(context.Background(), c)
					r.recordRemote(c.Revision, s)
					a = view(r, nonce)
					a.Probe = s
				case "enable", "disable", "save_connection", "pair_connection", "enable_encryption", "authorize_legacy":
					if r.gateway != nil {
						a = r.gateway.update(r, nonce, m)
					}
				case "apply":
					if r.gateway != nil {
						break
					}
					if r.configure(m.Config) == nil {
						a = view(r, nonce)
					} else {
						a = bad("invalid_revision")
					}
				case "stop":
					if r.gateway != nil && r.gateway.supervised {
						break
					}
					a = Answer{OK: true}
				}
				_ = json.NewEncoder(conn).Encode(a)
				if m.Op == "stop" && a.OK {
					select {
					case stop <- struct{}{}:
					default:
					}
				}
			}(conn)
		}
	}()
	select {
	case <-stop:
	case <-done:
	}
	_ = ctl.Close()
	_ = h.Close()
	r.encoder.Close()
	return 0
}
func exchange(m Command) (Answer, error) {
	c, e := dialControl()
	if e != nil {
		return Answer{}, e
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(18 * time.Second))
	if e = json.NewEncoder(c).Encode(m); e != nil {
		return Answer{}, e
	}
	var a Answer
	e = json.NewDecoder(io.LimitReader(c, 64<<10)).Decode(&a)
	return a, e
}

var controlDenied = errors.New("control IPC inaccessible")
var noPeer = errors.New("peer absent")
var procError = errors.New("process control failed")
var identRE = regexp.MustCompile("^[a-f0-9]{32}$")

func control(m Command) Answer {
	switch m.Op {
	case "start", "apply", "status", "probe", "stop", "enable", "disable", "save_connection", "pair_connection", "enable_encryption", "authorize_legacy":
	default:
		return bad("unknown_operation")
	}
	if m.Op == "start" && m.Gateway {
		if _, e := cliEndpoint(m.Config.Remote); m.Config.Remote != "" && e != nil {
			return bad("invalid_endpoint")
		}
	} else if (m.Op == "start" || m.Op == "apply") && !m.Config.valid() {
		return bad("invalid_configuration")
	}
	if m.Op == "start" || m.Op == "stop" || m.Op == "apply" {
		unlock, e := lockControl()
		if e != nil {
			return bad("control_busy")
		}
		defer unlock()
	}
	// Ask for status without sending the pair secret. Only subsequently talk to
	// the same-user, verified executable through its owner-only named pipe.
	a, e := exchange(Command{Op: "status"})
	if e == nil {
		if !a.OK || a.State == nil || !identRE.MatchString(a.State.Instance) {
			return bad("unverified_peer")
		}
		if m.Instance != "" && m.Instance != a.State.Instance {
			return bad("instance_changed")
		}
		if m.Op == "status" || m.Op == "start" {
			return a
		}
		m.Instance = a.State.Instance
		a, e = exchange(m)
		if e != nil {
			return bad("control_failed")
		}
		if m.Op == "stop" && a.OK {
			for until := time.Now().Add(3 * time.Second); time.Now().Before(until); {
				_, e = exchange(Command{Op: "status"})
				if errors.Is(e, noPeer) {
					return stopped()
				}
				time.Sleep(25 * time.Millisecond)
			}
			return bad("stop_not_confirmed")
		}
		return a
	}
	if errors.Is(e, controlDenied) {
		return bad("control_ipc_unavailable")
	}
	if !errors.Is(e, noPeer) {
		return bad("unverified_peer")
	}
	if m.Op == "status" || m.Op == "stop" {
		return stopped()
	}
	if m.Op != "start" {
		return bad("not_running")
	}
	if e = launch(m); e != nil {
		return bad("independent_launch_denied")
	}
	for until := time.Now().Add(4 * time.Second); time.Now().Before(until); {
		a, e = exchange(Command{Op: "status"})
		if e == nil && a.OK && a.State != nil && identRE.MatchString(a.State.Instance) {
			return a
		}
		time.Sleep(35 * time.Millisecond)
	}
	a = stopped()
	if a.State != nil && a.State.Status == "port_in_use" {
		return bad("loopback_port_in_use")
	}
	return bad("independent_start_not_verified")
}
func stopped() Answer {
	s := State{Status: "stopped", Remote: "untested", Events: []Event{}}
	l, e := net.Listen("tcp4", localAddr)
	if e != nil {
		s.Status = "port_in_use"
	} else {
		_ = l.Close()
	}
	return Answer{OK: true, State: &s}
}
