//go:build windows

package main

import (
	"encoding/base64"
	"golang.org/x/sys/windows"
	"unsafe"
)

func dpapi(b []byte, save bool) ([]byte, error) {
	if len(b) == 0 {
		return nil, errBad
	}
	in := windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
	var out windows.DataBlob
	var e error
	if save {
		e = windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		e = windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if e != nil {
		return nil, e
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	raw := unsafe.Slice(out.Data, int(out.Size))
	copyOut := append([]byte(nil), raw...)
	clear(raw)
	return copyOut, nil
}
func protectEnrollment(b []byte) (string, error) {
	r, e := dpapi(b, true)
	return base64.StdEncoding.EncodeToString(r), e
}
func unprotectEnrollment(s string) ([]byte, error) {
	r, e := base64.StdEncoding.Strict().DecodeString(s)
	if e != nil {
		return nil, e
	}
	return dpapi(r, false)
}
