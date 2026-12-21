//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	winio "github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var jobQuery = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

func independent() bool {
	var in uint32
	ok, _, _ := jobQuery.Call(uintptr(windows.CurrentProcess()), 0, uintptr(unsafe.Pointer(&in)))
	return ok != 0 && in == 0
}
func owner() (string, error) {
	u, e := windows.GetCurrentProcessToken().GetTokenUser()
	if e != nil {
		return "", e
	}
	return u.User.Sid.String(), nil
}
func pipeName(sid string) string { return `\\.\pipe\codex-relay-edge-orca-r1-` + sid }
func listenControl() (net.Listener, error) {
	sid, e := owner()
	if e != nil {
		return nil, e
	}
	return winio.ListenPipe(pipeName(sid), &winio.PipeConfig{SecurityDescriptor: "D:P(A;;GA;;;" + sid + ")", InputBufferSize: 8192, OutputBufferSize: 32768})
}
func dialControl() (net.Conn, error) {
	sid, e := owner()
	if e != nil {
		return nil, e
	}
	ctx, cancel := context.WithTimeout(context.Background(), 650*time.Millisecond)
	defer cancel()
	c, e := winio.DialPipeContext(ctx, pipeName(sid))
	if errors.Is(e, windows.ERROR_FILE_NOT_FOUND) {
		return nil, noPeer
	}
	if e != nil {
		return nil, e
	}
	if !sameServer(c, sid) {
		_ = c.Close()
		return nil, procError
	}
	return c, nil
}
func sameServer(c net.Conn, sid string) bool {
	fd, ok := c.(interface{ Fd() uintptr })
	if !ok {
		return false
	}
	var pid uint32
	if windows.GetNamedPipeServerProcessId(windows.Handle(fd.Fd()), &pid) != nil {
		return false
	}
	h, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if e != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var token windows.Token
	if windows.OpenProcessToken(h, windows.TOKEN_QUERY, &token) != nil {
		return false
	}
	defer token.Close()
	u, e := token.GetTokenUser()
	if e != nil || u.User.Sid.String() != sid {
		return false
	}
	buf := make([]uint16, 32768)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
		return false
	}
	me, e := os.Executable()
	if e != nil {
		return false
	}
	other := windows.UTF16ToString(buf[:n])
	if !strings.EqualFold(filepath.Clean(me), filepath.Clean(other)) {
		return false
	}
	a, e := os.Stat(me)
	if e != nil {
		return false
	}
	b, e := os.Stat(other)
	return e == nil && os.SameFile(a, b)
}
func launch(m Command) error {
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	b, e := json.Marshal(m)
	if e != nil {
		return e
	}
	defer clear(b)
	// Use an anonymous inherited pipe, never argv/env/on-disk config for secrets.
	// The child independently verifies it is OUTSIDE all jobs before opening HTTP.
	rd, wr, e := os.Pipe()
	if e != nil {
		return e
	}
	defer rd.Close()
	defer wr.Close()
	opt := func(flags uint32) (*exec.Cmd, error) {
		c := exec.Command(exe, "serve")
		c.Stdin = rd
		c.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot"), "USERPROFILE=" + os.Getenv("USERPROFILE")}
		c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: flags | windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP}
		return c, c.Start()
	}
	var c *exec.Cmd
	if !independent() {
		c, e = opt(windows.CREATE_BREAKAWAY_FROM_JOB)
		if errors.Is(e, windows.ERROR_ACCESS_DENIED) {
			c, e = opt(0)
		}
	} else {
		c, e = opt(0)
	}
	if e != nil {
		return e
	}
	defer c.Process.Release()
	rd.Close()
	_, e = bytes.NewReader(b).WriteTo(wr)
	return e
}

// Windows mutex ownership belongs to an OS thread, not a goroutine.
func lockControl() (func(), error) {
	sid, e := owner()
	if e != nil {
		return nil, e
	}
	d, e := windows.SecurityDescriptorFromString("D:P(A;;GA;;;" + sid + ")")
	if e != nil {
		return nil, e
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: d}
	n, e := windows.UTF16PtrFromString(`Global\CodexRelayEdge-Control-` + sid)
	if e != nil {
		return nil, e
	}
	h, e := windows.CreateMutexEx(sa, n, 0, windows.SYNCHRONIZE|windows.MUTEX_MODIFY_STATE)
	if h == 0 {
		return nil, e
	}
	runtime.LockOSThread()
	res, e := windows.WaitForSingleObject(h, 8000)
	if e != nil || (res != windows.WAIT_OBJECT_0 && res != windows.WAIT_ABANDONED) {
		runtime.UnlockOSThread()
		windows.CloseHandle(h)
		return nil, procError
	}
	return func() { windows.ReleaseMutex(h); windows.CloseHandle(h); runtime.UnlockOSThread() }, nil
}

func sessionServe() int { return 3 }
