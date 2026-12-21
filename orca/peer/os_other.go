//go:build !windows && !linux

package main

import (
	"net"
)

func independent() bool                    { return false }
func listenControl() (net.Listener, error) { return nil, procError }
func dialControl() (net.Conn, error)       { return nil, procError }
func launch(Command) error                 { return procError }
func lockControl() (func(), error)         { return nil, procError }

func sessionServe() int { return 3 }
