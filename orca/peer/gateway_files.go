package main

import (
	"encoding/json"
	"errors"
	"io"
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

// The endpoint and key are one binding. Never combine fields from different sources.
type connection struct {
	Endpoint string `json:"endpoint"`
	Key      string `json:"key"`
}

func (g *gateway) saveConnection(c Config) error {
	data, err := json.MarshalIndent(connection{Endpoint: c.Remote, Key: c.Key}, "", "  ")
	if err != nil {
		return err
	}
	return g.store("config.json", string(data)+"\n")
}

func (g *gateway) loadConnection(setupEndpoint string) (Config, error) {
	c := Config{Revision: 1}
	file := filepath.Join(g.dir, "config.json")
	if err := privatePath(file, false); err != nil {
		// Only the initial panel setup supplies a URL before pairing.
		if !errors.Is(err, os.ErrNotExist) || setupEndpoint == "" {
			return c, err
		}
		c.Remote, err = cliEndpoint(setupEndpoint)
		return c, err
	}
	f, err := os.Open(file)
	if err != nil {
		return c, err
	}
	defer f.Close()
	var pair connection
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if d.Decode(&pair) != nil || d.Decode(new(any)) != io.EOF {
		return c, errBad
	}
	c.Remote, err = cliEndpoint(pair.Endpoint)
	c.Key = pair.Key
	if err != nil || !c.valid() {
		return c, errBad
	}
	return c, nil
}

func loadGateway(dir, remote string) (*Relay, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := privatePath(dir, true); err != nil {
		return nil, err
	}
	g := &gateway{dir: dir}
	mode, err := g.read("mode")
	if err != nil || (mode != "" && mode != "compressed" && mode != "direct") {
		return nil, errBad
	}
	c, err := g.loadConnection(remote)
	if err != nil || c.Key == "" && mode == "compressed" {
		return nil, errBad
	}
	g.direct.Store(mode != "compressed")
	r, err := makeRelay(c, nil)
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
