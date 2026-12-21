package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

func (g *gateway) read(name string) (string, error) {
	p := filepath.Join(g.dir, name)
	if err := privatePath(p, false); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	b, err := os.ReadFile(p)
	return strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r"), err
}

func (g *gateway) store(name, value string) error {
	if err := privatePath(g.dir, true); err != nil {
		return err
	}
	p := filepath.Join(g.dir, name)
	if err := privatePath(p, false); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.CreateTemp(g.dir, ".saving-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.WriteString(value); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), p)
}

func loadGateway(dir, remote string) (*Relay, error) {
	endpoint, err := cliEndpoint(remote)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err = privatePath(dir, true); err != nil {
		return nil, err
	}
	g := &gateway{dir: dir}
	mode, err := g.read("mode")
	if err != nil || (mode != "" && mode != "compressed" && mode != "direct") {
		return nil, errBad
	}
	// Bind the saved key to one endpoint. Changing the endpoint requires explicit re-enrollment.
	bound, err := g.read("endpoint")
	if err != nil || (bound != "" && bound != endpoint) {
		return nil, errBad
	}
	key, err := g.read("realy.key")
	if err != nil || key != "" && !keyRE.MatchString(key) {
		return nil, errBad
	}
	if bound == "" && key != "" {
		if err := g.store("endpoint", endpoint); err != nil {
			return nil, err
		}
	}
	// First install is ordinary HTTPS. Missing keys never silently downgrade an enabled gateway.
	g.direct.Store(mode != "compressed")
	r, err := makeRelay(Config{Remote: endpoint, Key: key, Revision: 1}, nil)
	if err != nil {
		return nil, err
	}
	r.gateway = g
	return r, nil
}

func runGateway(remote string, supervised bool) int {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return 2
	}
	r, err := loadGateway(filepath.Join(home, ".orca", "codex-relay-edge"), remote)
	if err != nil {
		return 2
	}
	r.gateway.supervised = supervised
	return serveRelay(r)
}
