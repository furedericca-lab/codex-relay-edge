package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIEndpointAndPairInput(t *testing.T) {
	for _, s := range []string{"https://[::1]:4443", "https://[::1]:4443/", "https://[::1]:4443/v1/compress/"} {
		u, e := cliEndpoint(s)
		if e != nil || u != "https://[::1]:4443/v1/compress" {
			t.Fatalf("valid endpoint: %s %v", u, e)
		}
	}
	for _, s := range []string{"http://rs.example", "https://", "https://test@rs.example", "https://rs.example/v1/other", "https://rs.example?", "https://rs.example#", "https://rs.example/v1/%63ompress"} {
		if _, e := cliEndpoint(s); e == nil {
			t.Fatal("accepted invalid endpoint")
		}
	}
	for _, s := range []string{fixtureKey, fixtureKey + "\n", strings.Repeat("_", 128) + "\r\n"} {
		k, e := pipeKey(strings.NewReader(s))
		if e != nil || string(k) != strings.TrimRight(s, "\r\n") {
			t.Fatal("valid pipe credential refused")
		}
	}
	for _, s := range []string{"", strings.Repeat("z", 31), strings.Repeat("z", 129), fixtureKey + " ", fixtureKey + "\n" + fixtureKey, fixtureKey + "\r", fixtureKey + "\n\n"} {
		if _, e := pipeKey(strings.NewReader(s)); e == nil {
			t.Fatal("accepted invalid pipe input")
		}
	}
}

func TestCLIAndPanelProfilesAreInterchangeable(t *testing.T) {
	home := t.TempDir()
	const env = "CUSTOM_MODEL_ENV"
	const base = "model = \"existing-model\"\n"
	if e := os.WriteFile(filepath.Join(home, "config.toml"), []byte(base), 0600); e != nil {
		t.Fatal(e)
	}
	if e := cliProfile(home, env); e != nil {
		t.Fatal(e)
	}
	profile := filepath.Join(home, profileName)
	get := func(f string) []byte {
		b, e := os.ReadFile(f)
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	before := get(profile)
	if !strings.Contains(string(before), "env_key = \""+env+"\"") || strings.Contains(string(before), fixtureKey) {
		t.Fatal("bad profile")
	}
	if e := cliProfile(home, env); e != nil {
		t.Fatal(e)
	}
	if e := cliProfile(home, "DIFFERENT_ENV"); e == nil || !bytes.Equal(before, get(profile)) {
		t.Fatal("conflicting file overwritten")
	}
	if e := cliProfile(home, "BAD\\\"\\n"); e == nil {
		t.Fatal("invalid variable name accepted")
	}
	if string(get(filepath.Join(home, "config.toml"))) != base {
		t.Fatal("base config modified")
	}
	node, e := exec.LookPath("node")
	if e == nil {
		got, e := exec.Command(node, "--input-type=module", "-e", "import {profileText} from '../plugin/worker.mjs'; process.stdout.write(profileText('CUSTOM_MODEL_ENV'))").Output()
		if e != nil || !bytes.Equal(before, got) {
			t.Fatal("Go CLI and Orca profiles differ")
		}
	}
	if e := os.Remove(profile); e != nil {
		t.Fatal(e)
	}
	sentinel := filepath.Join(home, "other.toml")
	if e := os.WriteFile(sentinel, before, 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(sentinel, profile); e == nil {
		if cliProfile(home, env) == nil || !bytes.Equal(before, get(sentinel)) {
			t.Fatal("followed symlink")
		}
	}
}
