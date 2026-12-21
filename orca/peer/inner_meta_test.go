package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"testing"
)

func TestSharedMetadataInteroperabilityAndRecordBoundaries(t *testing.T) {
	b, e := os.ReadFile("../../testdata/inner-meta-v1.json")
	if e != nil {
		t.Fatal(e)
	}
	var cases []struct {
		Meta packetMeta
		Hex  string
	}
	if e = json.Unmarshal(b, &cases); e != nil {
		t.Fatal(e)
	}
	for _, v := range cases {
		exp, e := hex.DecodeString(v.Hex)
		if e != nil {
			t.Fatal(e)
		}
		raw, e := encodeMeta(v.Meta)
		if e != nil || !bytes.Equal(raw, exp) {
			t.Fatal("encoding differs from common vector", e)
		}
		got, e := decodeMeta(raw)
		if e != nil || !reflect.DeepEqual(v.Meta, got) {
			t.Fatal("round trip", e)
		}
		hv, ok := expandPublic(got.Headers)
		if !ok {
			t.Fatal("headers")
		}
		if v.Meta.Method == "PATCH" && (hv.Get("Authorization") != "Bearer synthetic.test.only" || !reflect.DeepEqual(hv.Values("x-codex-trace"), []string{"identical", "identical", "last"}) || hv.Get("X-Relay-Codec") != "zstd-r1") {
			t.Fatal("application headers changed")
		}
		for n := range raw {
			if _, e := decodeMeta(raw[:n]); e == nil {
				t.Fatal("incomplete metadata accepted")
			}
		}
		if _, e := decodeMeta(append(bytes.Clone(raw), 0)); e == nil {
			t.Fatal("extra metadata accepted")
		}
	}
	if _, ok := expandPublic(http.Header{":2": {}, "x-relay-codec": {"zstd-r1"}}); ok {
		t.Fatal("ambiguous header accepted")
	}
}
