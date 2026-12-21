package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/flynn/noise"
)

const sharedPrefix = "cre3."
const bootstrapLabel = "codex-relay-edge/bootstrap/1"
const sharedPrologue = "codex-relay-edge/pairing/1"

func isShared(k string) bool { return strings.HasPrefix(k, sharedPrefix) }
func sharedKey(k string) ([]byte, error) {
	if !isShared(k) || len(k) != len(sharedPrefix)+86 {
		return nil, errBad
	}
	b, e := base64.RawURLEncoding.Strict().DecodeString(k[len(sharedPrefix):])
	if e != nil || len(b) != 64 {
		clear(b)
		return nil, errBad
	}
	return b, nil
}
func configuredKey(k string) bool {
	if keyRE.MatchString(k) {
		return true
	}
	raw, e := sharedKey(k)
	clear(raw)
	return e == nil
}

// This independent half is only used in the existing authenticated/encrypted
// Standard admission record, not as a compatibility credential.
func sharedAdmission(k string) (string, error) {
	raw, e := sharedKey(k)
	if e != nil {
		return "", e
	}
	defer clear(raw)
	return "private_" + base64.RawURLEncoding.EncodeToString(raw[:32]), nil
}

func sharedPolicy(ctx context.Context, client *http.Client, c Config, material bool) (policyReply, error) {
	raw, e := sharedKey(c.Key)
	if e != nil {
		clear(raw)
		return policyReply{}, errBad
	}
	defer clear(raw)
	return policyExchange(ctx, client, c, material, raw[32:], false)
}

func bootstrapPolicy(ctx context.Context, client *http.Client, c Config) (policyReply, error) {
	if !keyRE.MatchString(c.Key) {
		return policyReply{}, errBad
	}
	mac := hmac.New(sha256.New, []byte(c.Key))
	mac.Write([]byte(bootstrapLabel))
	psk := mac.Sum(nil)
	defer clear(psk)
	return policyExchange(ctx, client, c, true, psk, true)
}

func policyExchange(ctx context.Context, client *http.Client, c Config, material bool, psk []byte, bootstrap bool) (policyReply, error) {
	var reply policyReply
	if client == nil || !c.valid() {
		return reply, errBad
	}
	label, route := sharedPrologue, "/.inner/pairing"
	if bootstrap {
		label, route = bootstrapLabel, "/.inner/bootstrap"
	}
	hs, e := noise.NewHandshakeState(noise.Config{CipherSuite: noise.NewCipherSuite(noise.DH25519, noise.CipherChaChaPoly, noise.HashSHA256), Random: rand.Reader, Pattern: noise.HandshakeNN, Initiator: true, Prologue: []byte(label), PresharedKey: psk, PresharedKeyPlacement: 0})
	if e != nil {
		return reply, errBad
	}
	flag := byte(0)
	if material {
		flag = 1
	}
	hello, _, _, e := hs.WriteMessage(nil, []byte{flag})
	if e != nil || len(hello) != 49 {
		return reply, errBad
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, "POST", c.Remote+route, bytes.NewReader(hello))
	if e != nil {
		return reply, errBad
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Cache-Control", "no-cache, no-store")
	// Even a normal TLS endpoint is just a carrier here. This request has no
	// relay key, model credential, mode selector, or model content in its headers.
	res, e := client.Do(req)
	if e != nil {
		return reply, e
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || one(res.Header, "Content-Type") != "application/octet-stream" || len(res.Header.Values("Content-Encoding")) != 0 || !freshPolicyResponse(res.Header) {
		return reply, errBad
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, 513))
	if e != nil || len(b) > 512 || len(b) <= 48 {
		return reply, errBad
	}
	plain, tx, rx, e := hs.ReadMessage(nil, b)
	if e != nil || tx == nil || rx == nil {
		return reply, errBad
	}
	defer clear(plain)
	d := json.NewDecoder(bytes.NewReader(plain))
	d.DisallowUnknownFields()
	if d.Decode(&reply) != nil || d.Decode(new(any)) != io.EOF || reply.Version != 1 || reply.Endpoint != "" {
		return policyReply{}, errBad
	}
	if bootstrap {
		if (reply.Mode != "standard" && reply.Mode != "forward-secret") || !isShared(reply.Material) || !configuredKey(reply.Material) {
			return policyReply{}, errBad
		}
		return reply, nil
	}
	switch reply.Mode {
	case "off":
		if !keyRE.MatchString(reply.Material) {
			return policyReply{}, errBad
		}
	case "standard":
		if material && !validPin(reply.Material) || !material && reply.Material != "" {
			return policyReply{}, errBad
		}
	case "forward-secret":
		if material && (!strings.HasPrefix(reply.Material, pairPrefix) || !validKey(reply.Material) || strings.Contains(reply.Material, "~")) || !material && reply.Material != "" {
			return policyReply{}, errBad
		}
	default:
		return policyReply{}, errBad
	}
	return reply, nil
}

func (a *autoEnrollment) resolveShared(ctx context.Context, c Config, use policyUse, binding string) (policyDecision, time.Duration) {
	state := enrollmentFile{Endpoint: c.Remote, Binding: binding}
	marker := "shared-" + binding + ".approved"
	saved, e := a.store.read(marker)
	if e != nil || saved != "" && saved != "1" {
		return policyDecision{"unverified", "pair_state_invalid", state}, 3 * time.Second
	}
	state.Approved = saved == "1"
	approved := state.Approved || use == policyApprove
	p, e := sharedPolicy(ctx, a.sharedClient, c, approved)
	if e != nil {
		return policyDecision{"unverified", "pair_shared_unverified", state}, 3 * time.Second
	}
	if p.Mode == "off" {
		state.Legacy = p.Material
		return policyDecision{p.Mode, "", state}, policyLease
	}
	if !approved {
		return policyDecision{p.Mode, "pair_enable_required", state}, policyLease
	}
	if p.Mode == "standard" {
		state.Medium = p.Material
	} else {
		state.High = p.Material
	}
	if !state.Approved {
		if a.store.store(marker, "1") != nil {
			return policyDecision{"unverified", "pair_state_invalid", state}, 3 * time.Second
		}
		state.Approved = true
	}
	return policyDecision{p.Mode, "", state}, policyLease
}
