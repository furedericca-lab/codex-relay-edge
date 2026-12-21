//go:build linux

package main

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// A session socket is only reachable inside a real, owner-only directory.
// Never use a bare name in the system temporary directory.
func ctrlDir() (string, error) {
	base := os.Getenv("XDG_RUNTIME_DIR")
	if base == "" {
		h, e := os.UserHomeDir()
		if e != nil {
			return "", e
		}
		base = filepath.Join(h, ".cache", "codex-relay-runtime")
		if e = os.MkdirAll(base, 0700); e != nil {
			return "", e
		}
	}
	if !filepath.IsAbs(base) {
		return "", procError
	}
	for _, dir := range []string{base, filepath.Join(base, "codex-relay-edge")} {
		if dir != base {
			if e := os.Mkdir(dir, 0700); e != nil && !errors.Is(e, os.ErrExist) {
				return "", e
			}
		}
		s, e := os.Lstat(dir)
		if e != nil {
			return "", e
		}
		u, ok := s.Sys().(*syscall.Stat_t)
		if !ok || !s.IsDir() || s.Mode().Perm()&0077 != 0 || int(u.Uid) != os.Getuid() {
			return "", procError
		}
	}
	d := filepath.Join(base, "codex-relay-edge")
	if len(filepath.Join(d, "peer.sock")) > 106 {
		return "", procError
	}
	return d, nil
}

func cred(c *net.UnixConn) (*unix.Ucred, error) {
	r, e := c.SyscallConn()
	if e != nil {
		return nil, e
	}
	var u *unix.Ucred
	var inner error
	e = r.Control(func(fd uintptr) { u, inner = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) })
	if e != nil {
		return nil, e
	}
	if inner != nil || u == nil || int(u.Uid) != os.Getuid() {
		return nil, procError
	}
	return u, nil
}
func sameExe(pid int32) bool {
	a, e := os.Stat("/proc/self/exe")
	if e != nil {
		return false
	}
	b, e := os.Stat("/proc/" + strconv.Itoa(int(pid)) + "/exe")
	return e == nil && os.SameFile(a, b)
}

type ownerListener struct{ *net.UnixListener }

func (l ownerListener) Accept() (net.Conn, error) {
	for {
		c, e := l.AcceptUnix()
		if e != nil {
			return nil, e
		}
		u, e := cred(c)
		if e == nil && sameExe(u.Pid) {
			return c, nil
		}
		c.Close()
	}
}
func listenControl() (net.Listener, error) {
	d, e := ctrlDir()
	if e != nil {
		return nil, e
	}
	p := filepath.Join(d, "peer.sock")
	// The controller serializes start/stop; remove only our user's stale socket.
	if s, err := os.Lstat(p); err == nil {
		u, ok := s.Sys().(*syscall.Stat_t)
		if !ok || s.Mode()&os.ModeSocket == 0 || int(u.Uid) != os.Getuid() {
			return nil, procError
		}
		c, e := net.DialTimeout("unix", p, 250*time.Millisecond)
		if e == nil {
			c.Close()
			return nil, procError
		}
		if !errors.Is(e, syscall.ECONNREFUSED) {
			return nil, e
		}
		if e = os.Remove(p); e != nil {
			return nil, e
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	l, e := net.ListenUnix("unix", &net.UnixAddr{Name: p, Net: "unix"})
	if e != nil {
		return nil, e
	}
	if e = os.Chmod(p, 0600); e != nil {
		l.Close()
		return nil, e
	}
	return ownerListener{l}, nil
}
func dialControl() (net.Conn, error) {
	d, e := ctrlDir()
	if e != nil {
		return nil, e
	}
	p := filepath.Join(d, "peer.sock")
	c, e := net.DialTimeout("unix", p, 650*time.Millisecond)
	if errors.Is(e, syscall.EPERM) || errors.Is(e, syscall.EACCES) {
		return nil, controlDenied
	}
	if errors.Is(e, os.ErrNotExist) || errors.Is(e, syscall.ECONNREFUSED) {
		return nil, noPeer
	}
	if e != nil {
		return nil, e
	}
	uc, ok := c.(*net.UnixConn)
	if !ok {
		c.Close()
		return nil, procError
	}
	u, e := cred(uc)
	if e != nil || !sameExe(u.Pid) {
		c.Close()
		return nil, procError
	}
	return c, nil
}
func appUnit() bool {
	b, e := os.ReadFile("/proc/self/cgroup")
	if e != nil {
		return true
	}
	for _, line := range strings.Split(string(b), "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		for _, part := range strings.Split(parts[2], "/") {
			if strings.HasPrefix(part, "app-") && (strings.HasSuffix(part, ".scope") || strings.HasSuffix(part, ".service")) {
				return true
			}
			if strings.Contains(strings.ToLower(part), "orca") && strings.HasSuffix(part, ".service") {
				return true
			}
		}
	}
	return false
}
func independent() bool { s, e := unix.Getsid(0); return e == nil && s == os.Getpid() && !appUnit() }
func launch(m Command) error {
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	r, w, e := os.Pipe()
	if e != nil {
		return e
	}
	defer r.Close()
	defer w.Close()
	c := exec.Command(exe, "serve")
	if appUnit() { // Leave the enclosing GUI app unit; no installed service, boot entry or key on disk.
		tool := "/usr/bin/systemd-run"
		if _, e := os.Stat(tool); e != nil {
			return procError
		}
		c = exec.Command(tool, "--user", "--scope", "--quiet", "--collect", "--", exe, "session-serve")
	}
	c.Stdin = r
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	c.Env = []string{}
	for _, k := range []string{"HOME", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "SSL_CERT_FILE", "SSL_CERT_DIR", "LANG"} {
		if v, ok := os.LookupEnv(k); ok {
			c.Env = append(c.Env, k+"="+v)
		}
	}
	if e = c.Start(); e != nil {
		return e
	}
	r.Close()
	defer c.Process.Release()
	return json.NewEncoder(w).Encode(m)
}
func sessionServe() int {
	// systemd-run --scope may exec us as group leader or as its child. If necessary
	// create a fresh session and pass only the already-inherited protected stdin.
	if independent() {
		return serve()
	}
	if appUnit() {
		return 3
	}
	exe, e := os.Executable()
	if e != nil {
		return 3
	}
	c := exec.Command(exe, "serve")
	c.Stdin = os.Stdin
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if e = c.Start(); e != nil {
		return 3
	}
	c.Process.Release()
	return 0
}
func lockControl() (func(), error) {
	d, e := ctrlDir()
	if e != nil {
		return nil, e
	}
	fd, e := unix.Open(filepath.Join(d, "control.lock"), unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if e != nil {
		return nil, e
	}
	var st unix.Stat_t
	if e = unix.Fstat(fd, &st); e != nil || int(st.Uid) != os.Getuid() || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&0077 != 0 {
		unix.Close(fd)
		return nil, procError
	}
	for until := time.Now().Add(8 * time.Second); ; {
		e = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if e == nil {
			return func() { _ = unix.Flock(fd, unix.LOCK_UN); _ = unix.Close(fd) }, nil
		}
		if !errors.Is(e, unix.EWOULDBLOCK) || time.Now().After(until) {
			unix.Close(fd)
			return nil, procError
		}
		time.Sleep(20 * time.Millisecond)
	}
}
