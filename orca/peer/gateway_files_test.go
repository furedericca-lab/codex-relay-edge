//go:build linux

package main

import (
	"os"
	"strings"
	"testing"
)

func TestGatewayConnectionFile(t *testing.T) {
	const url = "https://rs.invalid/v1/compress"
	g := &gateway{dir: t.TempDir()}
	if err := os.Chmod(g.dir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := loadGateway(g.dir, ""); err == nil {
		t.Fatal("normal startup without config")
	}
	if _, err := loadGateway(g.dir, url); err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("a", 40)
	if err := g.saveConnection(Config{Remote: url, Key: key}); err != nil {
		t.Fatal(err)
	}
	r, err := loadGateway(g.dir, "")
	if err != nil {
		t.Fatal(err)
	}
	c, _ := r.snapshot()
	if c.Remote != url || c.Key != key {
		t.Fatal("incorrect saved connection")
	}
	for _, bad := range []string{"", "{}", "{", "null", `{"endpoint":"https://test.invalid"}`} {
		if err := g.store("config.json", bad); err != nil {
			t.Fatal(err)
		}
		if _, err := loadGateway(g.dir, url); err == nil {
			t.Fatal("accepted invalid connection file")
		}
	}
}
