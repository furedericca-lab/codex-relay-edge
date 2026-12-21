package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/breml/rootcerts/embedded"
	"github.com/zalando/go-keyring"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const pairPolicy = "/.well-known/codex-relay-edge/v1/policy"
const pairEnroll = "/.well-known/codex-relay-edge/v1/enroll"
const policyLease = 40 * time.Second
const policyRenewAhead = 12 * time.Second

var dnsLabel = regexp.MustCompile("^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$")
var trustedPublicRoots = sync.OnceValue(func() *x509.CertPool {
	p := x509.NewCertPool()
	if !p.AppendCertsFromPEM([]byte(embedded.MozillaCACertificatesPEM())) {
		panic("invalid embedded public trust roots")
	}
	return p
})

func controlOrigin(remote string) (string, error) {
	u, e := url.Parse(remote)
	if e != nil || u.User != nil || u.Scheme != "https" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Path != "/v1/compress" {
		return "", errBad
	}
	h := strings.ToLower(u.Hostname())
	if net.ParseIP(h) != nil || !strings.Contains(h, ".") || len(h) > 234 {
		return "", errBad
	}
	for _, l := range strings.Split(h, ".") {
		if !dnsLabel.MatchString(l) {
			return "", errBad
		}
	}
	return "relay-pair." + h, nil
}

type policyReply struct {
	Version  int    `json:"version"`
	Endpoint string `json:"endpoint"`
	Mode     string `json:"mode"`
	Material string `json:"material,omitempty"`
}
type originHTTP struct {
	roots    *x509.CertPool
	dial     func(context.Context, string, string) (net.Conn, error)
	sessions tls.ClientSessionCache
	pool     *originPool
}

// One small HTTP transport for pinned public discovery, scoped to the exact
// configured authority. It never holds model credentials or enrollment POSTs.
type originIdentity struct {
	endpoint, host, pin string
	roots               *x509.CertPool
}

type originPool struct {
	sync.Mutex
	identity  originIdentity
	transport *http.Transport
}

func (p *originPool) transportFor(i originIdentity, makeTransport func() *http.Transport) *http.Transport {
	p.Lock()
	defer p.Unlock()
	if p.transport == nil || p.identity != i {
		if p.transport != nil {
			p.transport.CloseIdleConnections()
		}
		p.identity, p.transport = i, makeTransport()
	}
	return p.transport
}

func (p *originPool) discard(t *http.Transport) {
	p.Lock()
	defer p.Unlock()
	if p.transport == t {
		p.transport = nil
	}
	t.CloseIdleConnections()
}

func verifiedOriginPin(s tls.ConnectionState, host, knownPin string) (string, error) {
	if len(s.VerifiedChains) == 0 || len(s.PeerCertificates) == 0 {
		return "", errBad
	}
	leaf := s.PeerCertificates[0]
	// A wildcard used by a data-plane CDN is deliberately insufficient. Do not honor OS-added roots.
	if len(leaf.DNSNames) != 1 || !strings.EqualFold(leaf.DNSNames[0], host) || len(leaf.IPAddresses) != 0 || leaf.IsCA {
		return "", errBad
	}
	d := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	pin := base64.RawURLEncoding.EncodeToString(d[:])
	if knownPin != "" && knownPin != pin {
		return "", errBad
	}
	return pin, nil
}

func freshPolicyResponse(h http.Header) bool {
	if len(h.Values("Age")) != 0 {
		return false
	}
	for _, v := range h.Values("Cache-Control") {
		for _, x := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(x), "no-store") {
				return true
			}
		}
	}
	return false
}

func (o originHTTP) get(ctx context.Context, remote, knownPin, bearer string, enable bool) (policyReply, string, error) {
	var reply policyReply
	h, e := controlOrigin(remote)
	if e != nil {
		return reply, "", errBad
	}
	roots := o.roots
	if roots == nil {
		roots = trustedPublicRoots()
	}
	pooled := !enable && validPin(knownPin) && o.pool != nil
	makeTransport := func() *http.Transport {
		cfg := &tls.Config{MinVersion: tls.VersionTLS13, ServerName: h, RootCAs: roots, NextProtos: []string{"http/1.1"}, VerifyConnection: func(s tls.ConnectionState) error {
			_, err := verifiedOriginPin(s, h, knownPin)
			return err
		}}
		// TLS resumption trims bytes when the bounded connection is not reusable.
		// VerifyConnection enforces the exact SAN and pin, including on resumption.
		if validPin(knownPin) {
			cfg.ClientSessionCache = o.sessions
		}
		return &http.Transport{Proxy: nil, TLSClientConfig: cfg, DialContext: o.dial, DisableCompression: true, DisableKeepAlives: !pooled, MaxIdleConns: 1, MaxIdleConnsPerHost: 1, MaxConnsPerHost: 1, IdleConnTimeout: 3 * time.Second, ResponseHeaderTimeout: 3 * time.Second, MaxResponseHeaderBytes: 8192}
	}
	var t *http.Transport
	valid := false
	if pooled {
		t = o.pool.transportFor(originIdentity{remote, h, knownPin, roots}, makeTransport)
		defer func() {
			if !valid {
				o.pool.discard(t)
			}
		}()
	} else {
		t = makeTransport()
		defer t.CloseIdleConnections()
	}
	c := &http.Client{Transport: t, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	method, p := "GET", pairPolicy
	if enable {
		method, p = "POST", pairEnroll
		if !keyRE.MatchString(bearer) {
			return reply, "", errBad
		}
	}
	req, e := http.NewRequestWithContext(ctx, method, "https://"+net.JoinHostPort(h, "9443")+p, nil)
	if e != nil {
		return reply, "", errBad
	}
	if enable {
		req.Header.Set("Authorization", "Bearer "+bearer)
	} else {
		req.Header.Set("Cache-Control", "no-cache, no-store")
	}
	res, e := c.Do(req)
	if e != nil {
		return reply, "", e
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || one(res.Header, "Content-Type") != "application/json" || len(res.Header.Values("Content-Encoding")) != 0 || res.TLS == nil || pooled && !freshPolicyResponse(res.Header) {
		return reply, "", errBad
	}
	pin, e := verifiedOriginPin(*res.TLS, h, knownPin)
	if e != nil {
		return reply, "", e
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, 4097))
	if e != nil || len(b) > 4096 {
		return reply, "", errBad
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&reply) != nil || d.Decode(new(any)) != io.EOF || reply.Version != 1 || reply.Endpoint != remote {
		return policyReply{}, "", errBad
	}
	switch reply.Mode {
	case "off":
		if reply.Material != "" {
			return policyReply{}, "", errBad
		}
	case "standard":
		if enable && !validPin(reply.Material) {
			return policyReply{}, "", errBad
		}
	case "forward-secret":
		if enable && (!strings.HasPrefix(reply.Material, pairPrefix) || !validKey(reply.Material) || strings.Contains(reply.Material, "~")) {
			return policyReply{}, "", errBad
		}
	default:
		return policyReply{}, "", errBad
	}
	if !enable && reply.Material != "" {
		return policyReply{}, "", errBad
	}
	valid = true
	return reply, pin, nil
}

type enrollmentFile struct {
	Endpoint, Binding, Pin string
	Approved               bool
	Medium                 string
	High                   string `json:"-"`
	HighInVault            bool
	Legacy                 string `json:"-"`
}

// Only the peer owns this state. Status responses contain neither material nor fingerprints.
type enrollmentVault interface {
	get(string) (string, error)
	put(string, string) error
}
type osEnrollmentVault struct{}

const highVaultService = "Codex Relay Edge / protected peer"

func (osEnrollmentVault) get(account string) (string, error) {
	return keyring.Get(highVaultService, account)
}
func (osEnrollmentVault) put(account, secret string) error {
	return keyring.Set(highVaultService, account, secret)
}

type autoEnrollment struct {
	vault         enrollmentVault
	mu            sync.Mutex
	store         *gateway
	trusted       originHTTP
	sharedClient  *http.Client
	activeBinding string
	state         enrollmentFile
	mode, reason  string
	until         time.Time
	refresh       sync.Mutex
}

func enrollmentBinding(c Config) string {
	base, _ := binding(c.Key)
	x := sha256.Sum256([]byte(c.Remote + "\x00" + base))
	return fmt.Sprintf("%x", x[:])
}
func (a *autoEnrollment) disk(c Config) (enrollmentFile, error) {
	b := enrollmentBinding(c)
	p, e := a.store.read("origin-" + b + ".json")
	v := enrollmentFile{Endpoint: c.Remote, Binding: b}
	marker, me := a.store.read("origin-" + b + ".trusted")
	if e != nil || me != nil || (p == "") != (marker == "") {
		return v, errBad
	}
	if p == "" {
		return v, nil
	}
	s, e := unprotectEnrollment(p)
	if e != nil || json.Unmarshal(s, &v) != nil || v.Endpoint != c.Remote || v.Binding != b || v.Pin != marker || !validPin(v.Pin) || v.Medium != "" && !validPin(v.Medium) || v.High != "" && (!strings.HasPrefix(v.High, pairPrefix) || !validKey(v.High)) {
		return enrollmentFile{}, errBad
	}
	return v, nil
}

// Opening the OS vault is needed only for a verified forward-secret policy.
// An unavailable, previously established vault entry must never trigger provisioning.
func (a *autoEnrollment) loadHigh(v *enrollmentFile) error {
	q, e := a.vault.get(v.Binding)
	if e != nil || !strings.HasPrefix(q, pairPrefix) || !validKey(q) || strings.Contains(q, "~") {
		return errVault
	}
	v.High = q
	return nil
}

var errVault = errors.New("OS pairing vault unavailable")

func (a *autoEnrollment) save(v enrollmentFile) error {
	if v.High != "" && !v.HighInVault {
		if a.vault.put(v.Binding, v.High) != nil {
			return errVault
		}
		v.HighInVault = true
	}
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	p, e := protectEnrollment(b)
	if e != nil {
		return e
	}
	// Separate durable public marker: a missing/truncated enrollment file cannot become new trust.
	marker, e := a.store.read("origin-" + v.Binding + ".trusted")
	if e != nil || marker != "" && marker != v.Pin {
		return errBad
	}
	if marker == "" {
		if e = a.store.store("origin-"+v.Binding+".trusted", v.Pin); e != nil {
			return e
		}
	}
	return a.store.store("origin-"+v.Binding+".json", p)
}

type policyUse uint8

const (
	policyStatus policyUse = iota
	policyDispatch
	policyRenew
	policyApprove
)

type policyDecision struct {
	mode, reason string
	state        enrollmentFile
}

func (a *autoEnrollment) cached(b string, use policyUse) (policyDecision, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	remaining := time.Until(a.until)
	valid := a.activeBinding == b && remaining > 0 && use != policyApprove
	// A verified Off observation may inform the UI, but is not reusable consent
	// to send a new request without inner encryption. Legacy authorization is a
	// separate, explicit compatibility policy and has never been verified Off.
	if use == policyDispatch && a.mode == "off" {
		valid = false
	}
	// Refresh protected state before its lease expires so a healthy warm lane
	// keeps serving while the independent origin check is in flight.
	if use == policyRenew && a.reason == "" && (a.mode == "standard" || a.mode == "forward-secret") && remaining <= policyRenewAhead {
		valid = false
	}
	return policyDecision{a.mode, a.reason, a.state}, valid
}

func (a *autoEnrollment) resolve(ctx context.Context, c Config, use policyUse) policyDecision {
	b := enrollmentBinding(c)
	if d, ok := a.cached(b, use); ok {
		return d
	}
	a.refresh.Lock()
	defer a.refresh.Unlock()
	if d, ok := a.cached(b, use); ok {
		return d
	}
	if isShared(c.Key) {
		d, ttl := a.resolveShared(ctx, c, use, b)
		return a.record(b, d, ttl)
	}
	click := use == policyApprove
	state, e := a.disk(c)
	mode, reason := "unverified", ""
	commit := false
	ttl := policyLease
	if e != nil {
		reason = "pair_state_invalid"
		if errors.Is(e, errVault) {
			reason = "pair_vault_unavailable"
		}
	} else {
		var d policyReply
		var pin string
		d, pin, e = a.trusted.get(ctx, c.Remote, state.Pin, "", false)
		if e != nil {
			reason = "pair_origin_unverified"
			ttl = 3 * time.Second
			// Only an established legacy profile with no existing trust pin can continue while discovery is
			// unresolved. This is explicitly shown as unverified legacy, never reported as confirmed low.
			var dns *net.DNSError
			_, unsupported := controlOrigin(c.Remote)
			if state.Pin == "" && ((errors.As(e, &dns) && dns.IsNotFound) || unsupported != nil) {
				consent, ce := a.store.read("legacy-authorization")
				if ce != nil {
					reason = "pair_state_invalid"
				} else if consent == b {
					mode, reason = "legacy-unverified", ""
				} else {
					mode, reason = "legacy-consent", "pair_legacy_consent_required"
				}
			}
		} else {
			mode = d.Mode
			if state.Pin == "" {
				state.Pin = pin
				commit = true
			}
			if mode != "off" {
				have := state.Medium
				if mode == "forward-secret" {
					if state.HighInVault && a.loadHigh(&state) != nil {
						reason = "pair_vault_unavailable"
					}
					have = state.High
				}
				if reason == "" && have == "" && (click || state.Approved) {
					v, again, x := a.trusted.get(ctx, c.Remote, pin, c.Key, true)
					if x != nil || again != pin || v.Mode != mode {
						reason = "pair_origin_unverified"
						ttl = 3 * time.Second
					} else {
						state.Approved = true
						if mode == "standard" {
							state.Medium = v.Material
						} else {
							state.High = v.Material
						}
						commit = true
					}
				} else if !state.Approved {
					reason = "pair_enable_required"
				}
			}
			if commit {
				if e := a.save(state); e != nil {
					reason = "pair_state_invalid"
					if errors.Is(e, errVault) {
						reason = "pair_vault_unavailable"
					}
				}
			}
		}
	}
	return a.record(b, policyDecision{mode, reason, state}, ttl)
}

func (a *autoEnrollment) record(b string, d policyDecision, ttl time.Duration) policyDecision {
	a.mu.Lock()
	a.state = d.state
	a.activeBinding = b
	a.mode = d.mode
	a.reason = d.reason
	a.until = time.Now().Add(ttl)
	a.mu.Unlock()
	return d
}

func (a *autoEnrollment) update(ctx context.Context, c Config, click bool) string {
	use := policyStatus
	if click {
		use = policyApprove
	}
	d := a.resolve(ctx, c, use)
	if click && d.reason == "" {
		switch d.mode {
		case "off":
			return "pair_not_required"
		case "standard", "forward-secret":
			// Only a verified, protected policy may acknowledge an enable/retry action.
		default:
			return "pair_origin_unverified"
		}
	}
	return d.reason
}

// An explicit exception for a known historical peer, scoped to the *saved* URL/bearer.
// TLS or authentication errors, a recorded pin, or a verified policy can never take this path.
func (a *autoEnrollment) consentLegacy(ctx context.Context, c Config) string {
	if a == nil || !keyRE.MatchString(c.Key) {
		return "pair_origin_unverified"
	}
	if reason := a.update(ctx, c, false); reason != "pair_legacy_consent_required" {
		return "pair_origin_unverified"
	}
	a.refresh.Lock()
	a.mu.Lock()
	b := enrollmentBinding(c)
	eligible := a.activeBinding == b && a.mode == "legacy-consent" && a.reason == "pair_legacy_consent_required" && time.Now().Before(a.until)
	a.mu.Unlock()
	disk, e := a.disk(c)
	if !eligible || e != nil || disk.Pin != "" {
		a.refresh.Unlock()
		return "pair_origin_unverified"
	}
	if e = a.store.store("legacy-authorization", b); e != nil {
		a.refresh.Unlock()
		return "storage_failed"
	}
	a.mu.Lock()
	a.until = time.Time{}
	a.mu.Unlock()
	a.refresh.Unlock()
	return a.update(ctx, c, false)
}
func (a *autoEnrollment) selectConfig(ctx context.Context, c Config, use policyUse) (Config, string, string) {
	if isShared(c.Key) && a == nil {
		return c, "", "pair_shared_unverified"
	}
	if a == nil || c.Key == "" || isEnrollment(c.Key) {
		return c, "", ""
	}
	d := a.resolve(ctx, c, use)
	if d.reason != "" {
		return c, d.mode, d.reason
	}
	switch d.mode {
	case "off":
		if isShared(c.Key) {
			c.Key = d.state.Legacy
		}
	case "legacy-unverified":
		if isShared(c.Key) {
			return c, d.mode, "pair_shared_unverified"
		}
	case "standard":
		if !d.state.Approved || !validPin(d.state.Medium) {
			return c, d.mode, "pair_enable_required"
		}
		if isShared(c.Key) {
			admission, e := sharedAdmission(c.Key)
			if e != nil {
				return c, d.mode, "pair_shared_unverified"
			}
			c.Key = admission
		}
		c.Key += "~" + d.state.Medium
	case "forward-secret":
		if !d.state.Approved || d.state.High == "" {
			return c, d.mode, "pair_enable_required"
		}
		c.Key = d.state.High
	default:
		return c, d.mode, "pair_origin_unverified"
	}
	return c, d.mode, ""
}

func (a *autoEnrollment) effective(ctx context.Context, c Config) (Config, string, string) {
	return a.selectConfig(ctx, c, policyStatus)
}

func (a *autoEnrollment) forDispatch(ctx context.Context, c Config) (Config, string, string) {
	return a.selectConfig(ctx, c, policyDispatch)
}

// Do not use a plain decision overtaken by a locally observed policy change
// while preparing the outbound request. A remote change after authorization
// cannot recall a request already dispatched.
func (a *autoEnrollment) stillOff(c Config) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.activeBinding == enrollmentBinding(c) && a.mode == "off" && a.reason == "" && time.Now().Before(a.until)
}

func (a *autoEnrollment) display(c Config) (string, bool) {
	if a == nil || c.Key == "" || isEnrollment(c.Key) {
		return "", false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.activeBinding != enrollmentBinding(c) || !time.Now().Before(a.until) {
		return "unverified", false
	}
	if a.reason != "" && a.reason != "pair_enable_required" && a.reason != "pair_legacy_consent_required" {
		return "unverified", false
	}
	return a.mode, a.reason == "pair_enable_required"
}
func (r *Relay) enrollment() *autoEnrollment {
	if r.gateway == nil {
		return nil
	}
	return r.gateway.enroll
}

// A live gateway refreshes trusted policy even while the status panel is closed.
func (r *Relay) watchPolicy(done <-chan struct{}) {
	a := r.enrollment()
	if a == nil {
		return
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		c, _ := r.snapshot()
		if c.Key != "" && !isEnrollment(c.Key) {
			_ = a.resolve(context.Background(), c, policyRenew)
		}
		select {
		case <-done:
			return
		case <-ticker.C:
		}
	}
}
