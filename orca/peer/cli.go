package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"
)

const cliUsage = `Usage: codex-relay-peer run --remote https://YOUR-RS-HOST [options]
  --model-env NAME   Model API key variable used by Codex (default OPENAI_API_KEY).
  --key-stdin        Read one pairing key from a pipe instead of a hidden prompt.

Runs in the foreground on 127.0.0.1:8792. Keep it open; Ctrl+C stops it.
After startup use 'codex --profile codex-relay' in the same OS or WSL distribution.
The dedicated profile contains no keys. No desktop, keyring or OS service is required.
`

var modelEnvRE = regexp.MustCompile("^[a-zA-Z_][a-zA-Z0-9_]{0,95}$")

const profileName = "codex-relay.config.toml"

func cliEndpoint(raw string) (string, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || strings.ContainsAny(raw, "?#") {
		return "", errors.New("expected an HTTPS RS origin or /v1/compress base without credentials, query or fragment")
	}
	switch u.EscapedPath() {
	case "", "/", "/v1/compress", "/v1/compress/":
	default:
		return "", errors.New("expected an HTTPS RS origin or /v1/compress base")
	}
	u.Path = "/v1/compress"
	u.RawPath = ""
	return u.String(), nil
}

// Keep this byte-identical to the managed Orca profile. Publishing must never
// overwrite a user-edited profile, including one created concurrently.
func cliProfile(home, env string) error {
	if !filepath.IsAbs(home) || !modelEnvRE.MatchString(env) {
		return errors.New("invalid Codex home or model-key variable name")
	}
	data := []byte("# Managed by Codex Relay Edge. Select with: codex --profile codex-relay\nmodel_provider = \"codex_relay_edge\"\n\n[model_providers.codex_relay_edge]\nname = \"Codex Relay Edge\"\nbase_url = \"http://" + localAddr + "/v1/compress\"\nwire_api = \"responses\"\nsupports_websockets = false\nenv_key = \"" + env + "\"\n")
	if e := os.MkdirAll(home, 0700); e != nil {
		return errors.New("cannot create the Codex home directory")
	}
	path := filepath.Join(home, profileName)
	match := func() error {
		st, e := os.Lstat(path)
		if e != nil {
			return e
		}
		conflict := errors.New("profile conflict: existing codex-relay.config.toml was not changed")
		if !st.Mode().IsRegular() || st.Size() != int64(len(data)) {
			return conflict
		}
		f, e := os.Open(path)
		if e != nil {
			return conflict
		}
		defer f.Close()
		now, e := f.Stat()
		if e != nil || !os.SameFile(st, now) {
			return conflict
		}
		existing, e := io.ReadAll(io.LimitReader(f, int64(len(data))+1))
		if e != nil || !bytes.Equal(existing, data) {
			return conflict
		}
		return nil
	}
	if e := match(); e == nil {
		return nil
	} else if !errors.Is(e, os.ErrNotExist) {
		return errors.New("profile conflict: existing codex-relay.config.toml was not changed")
	}
	// Hard link publishes a complete, closed file and fails if the destination exists.
	f, e := os.CreateTemp(home, ".relay-profile-*")
	if e != nil {
		return errors.New("cannot stage the dedicated Codex profile")
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		return errors.New("cannot write the dedicated Codex profile")
	}
	if e = os.Link(f.Name(), path); e == nil {
		return nil
	}
	if errors.Is(e, os.ErrExist) && match() == nil {
		return nil
	}
	return errors.New("could not install the dedicated Codex profile without overwriting; check permissions, file conflicts and hard-link support")
}

func pipeKey(r io.Reader) ([]byte, error) {
	// The extra byte detects overlong input; permit at most CRLF after 172 ASCII bytes including an optional public pin.
	b, e := io.ReadAll(io.LimitReader(r, 175))
	if e != nil || len(b) > 174 {
		clear(b)
		return nil, errors.New("invalid pairing key from stdin")
	}
	k := bytes.TrimSuffix(b, []byte("\r\n"))
	if len(k) == len(b) {
		k = bytes.TrimSuffix(k, []byte("\n"))
	}
	if !validKey(string(k)) {
		clear(b)
		return nil, errors.New("invalid pairing key from stdin")
	}
	return k, nil
}

func promptKey(ctx context.Context, piped bool) ([]byte, error) {
	fd := int(os.Stdin.Fd())
	if piped {
		st, e := os.Stdin.Stat()
		if e != nil || st.Mode()&os.ModeNamedPipe == 0 {
			return nil, errors.New("--key-stdin requires a pipe from a secret provider")
		}
	} else if !term.IsTerminal(fd) {
		return nil, errors.New("no interactive terminal: pipe the pairing key from a secret provider using --key-stdin")
	}
	type result struct {
		key []byte
		err error
	}
	ch := make(chan result, 1)
	if piped {
		go func() { k, e := pipeKey(os.Stdin); ch <- result{k, e} }()
	} else {
		// Disable echo before displaying the prompt. The reader never changes terminal modes;
		// cancelling can always restore the original state without racing it.
		state, e := term.MakeRaw(fd)
		if e != nil {
			return nil, errors.New("cannot read terminal mode")
		}
		defer func() { _ = term.Restore(fd, state) }()
		terminal := term.NewTerminal(struct {
			io.Reader
			io.Writer
		}{os.Stdin, os.Stderr}, "")
		go func() {
			line, e := terminal.ReadPassword("RS pairing key (hidden): ")
			if errors.Is(e, term.ErrPasteIndicator) {
				e = nil
			}
			ch <- result{[]byte(line), e}
		}()
	}
	select {
	case <-ctx.Done():
		return nil, context.Canceled
	case r := <-ch:
		if !piped && errors.Is(r.err, io.EOF) {
			return nil, context.Canceled
		}
		if r.err != nil || !validKey(string(r.key)) {
			clear(r.key)
			return nil, errors.New("invalid pairing key or pinned RS public key")
		}
		return r.key, nil
	}
}

func runCLI(args []string) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Print(cliUsage)
		return 0
	}
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // Flag errors must never echo untrusted arguments.
	remote := fs.String("remote", "", "")
	env := fs.String("model-env", "OPENAI_API_KEY", "")
	piped := fs.Bool("key-stdin", false, "")
	if e := fs.Parse(args); e != nil || fs.NArg() != 0 || *remote == "" || !modelEnvRE.MatchString(*env) {
		fmt.Fprint(os.Stderr, cliUsage)
		return 2
	}
	endpoint, e := cliEndpoint(*remote)
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		return 2
	}
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		h, e := os.UserHomeDir()
		if e != nil {
			fmt.Fprintln(os.Stderr, "cannot locate Codex home")
			return 2
		}
		home = filepath.Join(h, ".codex")
	}
	if !filepath.IsAbs(home) {
		fmt.Fprintln(os.Stderr, "CODEX_HOME must be an absolute path")
		return 2
	}

	// Reserve only the same-environment IPv4 loopback. Never attach to or stop
	// another process on this port, including an existing Orca-managed peer.
	l, e := net.Listen("tcp4", localAddr)
	if e != nil {
		fmt.Fprintln(os.Stderr, "cannot bind 127.0.0.1:8792; check the port before sending requests")
		return 4
	}
	defer l.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	key, e := promptKey(ctx, *piped)
	if ctx.Err() != nil || errors.Is(e, context.Canceled) {
		return 0
	}
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		return 2
	}
	cfg := Config{Remote: endpoint, Key: string(key), Revision: 1}
	clear(key)
	r, e := newRelay(cfg, nil)
	if e != nil {
		fmt.Fprintln(os.Stderr, "invalid relay configuration")
		return 2
	}
	defer r.client.CloseIdleConnections()
	// Only pair-auth probe; never send a model key or consume an inference here.
	p := r.probe(ctx, cfg)
	if ctx.Err() != nil {
		return 0
	}
	if p != "reachable" {
		fmt.Fprintln(os.Stderr, "pair probe:", p)
		return 1
	}
	if e := cliProfile(home, *env); e != nil {
		fmt.Fprintln(os.Stderr, e)
		return 1
	}

	h := localHTTPServer(r)
	h.BaseContext = func(net.Listener) context.Context { return ctx }
	done := make(chan error, 1)
	go func() { done <- h.Serve(l) }()
	fmt.Fprintln(os.Stderr, "Ready on http://"+localAddr+"/v1/compress; use codex --profile codex-relay. Ctrl+C to stop.")
	select {
	case <-ctx.Done():
		timeout, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if e := h.Shutdown(timeout); e != nil {
			_ = h.Close()
		}
		<-done
		return 0
	case e := <-done:
		if !errors.Is(e, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "local HTTP listener stopped unexpectedly")
			return 1
		}
		return 0
	}
}
