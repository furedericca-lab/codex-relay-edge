//go:build !linux

package main

import "os"

// On Windows a new directory inherits the current user's profile ACL.
// Do not follow links or junctions when reading or replacing a pairing file.
func privatePath(path string, dir bool) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || st.IsDir() != dir || (!dir && !st.Mode().IsRegular()) {
		return errBad
	}
	return nil
}
