//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"golang.org/x/sys/windows"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unsafe"
)

// Disposable native Windows user, idle 8792, one previously extracted, hash-checked
// package. Never run on an installed/active user's relay. No external model connection.
func TestPackagedWindowsJobLifecycle(t *testing.T) {
	exe := os.Getenv("ORCA_TEST_DISPOSABLE_WINDOWS_PEER")
	if exe == "" {
		t.Skip("set only in an isolated Windows test user with an unused port")
	}
	run := func(m Command) Answer {
		c := exec.Command(exe, "control")
		b, _ := json.Marshal(m)
		c.Stdin = bytes.NewReader(b)
		o, e := c.Output()
		var a Answer
		if json.Unmarshal(o, &a) != nil {
			t.Fatalf("native control failed: %T", e)
		}
		return a
	}
	// Refuse to interrupt unrelated processes or attach to a previously running relay.
	st := run(Command{Op: "status"})
	if !st.OK || st.State == nil || st.State.Status != "stopped" {
		t.Skip("test user is not in a clean, stopped state")
	}
	c := Config{"https://127.0.0.1:1/v1/compress", strings.Repeat("t", 40), 1}
	var instance string
	t.Cleanup(func() {
		if instance != "" {
			_ = run(Command{Op: "stop", Instance: instance})
		}
	})
	for _, permit := range []bool{true, false} {
		j, e := windows.CreateJobObject(nil, nil)
		if e != nil {
			t.Fatal(e)
		}
		info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		if permit {
			info.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK
		}
		if _, e = windows.SetInformationJobObject(j, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); e != nil {
			windows.CloseHandle(j)
			t.Fatal(e)
		}
		child := exec.Command(exe, "control")
		rd, e := child.StdinPipe()
		if e != nil {
			t.Fatal(e)
		}
		var buf bytes.Buffer
		child.Stdout = &buf
		if e = child.Start(); e != nil {
			t.Fatal(e)
		}
		p, e := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(child.Process.Pid))
		if e != nil {
			child.Process.Kill()
			windows.CloseHandle(j)
			t.Fatal(e)
		}
		e = windows.AssignProcessToJobObject(j, p)
		windows.CloseHandle(p)
		if e != nil {
			child.Process.Kill()
			windows.CloseHandle(j)
			t.Fatalf("cannot apply test job: %v", e)
		}
		json.NewEncoder(rd).Encode(Command{Op: "start", Config: c})
		rd.Close()
		_ = child.Wait()
		windows.CloseHandle(j)
		var a Answer
		if json.Unmarshal(buf.Bytes(), &a) != nil {
			t.Fatal("bad control reply")
		}
		if !permit {
			if a.OK || run(Command{Op: "status"}).State.Status != "stopped" {
				t.Fatal("unsupported job must refuse rather than report a fragile process")
			}
			continue
		}
		if !a.OK || a.State == nil {
			t.Fatalf("breakaway: %s", a.Code)
		}
		instance = a.State.Instance
		time.Sleep(100 * time.Millisecond)
		next := run(Command{Op: "start", Config: c})
		if !next.OK || next.State.Instance != instance {
			t.Fatal("job close killed peer or duplicate created")
		}
		if !run(Command{Op: "stop", Instance: instance}).OK {
			t.Fatal("stop failed")
		}
		instance = ""
		if run(Command{Op: "status"}).State.Status != "stopped" {
			t.Fatal("manual stop not retained")
		}
	}
}
