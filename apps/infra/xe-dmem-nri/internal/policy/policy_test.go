package policy_test

import (
	"errors"
	"testing"

	"github.com/tekmora/xevisor/apps/infra/xe-dmem-nri/internal/policy"
)

func TestParseValid(t *testing.T) {
	p, err := policy.Parse(`{"version":1,"containers":{"inference":{"maxBytes":12884901888}}}`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got, ok := p.Lookup("inference")
	if !ok || got != 12884901888 {
		t.Fatalf("Lookup(inference) = %d,%v want 12884901888,true", got, ok)
	}
	if _, ok := p.Lookup("sidecar"); ok {
		t.Fatal("Lookup(sidecar) should not match")
	}
}

func TestParseRejects(t *testing.T) {
	cases := map[string]string{
		"empty":                "",
		"not json":             "not-json",
		"truncated":            `{"version":1,`,
		"array":                `[1,2,3]`,
		"trailing content":     `{"version":1,"containers":{"a":{"maxBytes":268435456}}} garbage`,
		"wrong version":        `{"version":2,"containers":{"a":{"maxBytes":268435456}}}`,
		"missing version":      `{"containers":{"a":{"maxBytes":268435456}}}`,
		"no containers":        `{"version":1,"containers":{}}`,
		"unknown top field":    `{"version":1,"limit":5,"containers":{"a":{"maxBytes":268435456}}}`,
		"unknown inner field":  `{"version":1,"containers":{"a":{"maxBytes":268435456,"maxMi":1}}}`,
		"below minimum":        `{"version":1,"containers":{"a":{"maxBytes":1048576}}}`,
		"zero":                 `{"version":1,"containers":{"a":{"maxBytes":0}}}`,
		"negative":             `{"version":1,"containers":{"a":{"maxBytes":-268435456}}}`,
		"fractional":           `{"version":1,"containers":{"a":{"maxBytes":268435456.5}}}`,
		"string bytes":         `{"version":1,"containers":{"a":{"maxBytes":"12Gi"}}}`,
		"uint64 overflow":      `{"version":1,"containers":{"a":{"maxBytes":18446744073709551616}}}`,
		"empty container name": `{"version":1,"containers":{"":{"maxBytes":268435456}}}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := policy.Parse(raw); err == nil {
				t.Fatalf("Parse(%q) succeeded, want error", raw)
			}
		})
	}
}

func TestParseErrorKinds(t *testing.T) {
	if _, err := policy.Parse(`{"version":7,"containers":{"a":{"maxBytes":268435456}}}`); !errors.Is(err, policy.ErrVersion) {
		t.Fatalf("want ErrVersion, got %v", err)
	}
	if _, err := policy.Parse(`{"version":1,"containers":{"a":{"maxBytes":1024}}}`); !errors.Is(err, policy.ErrTooSmall) {
		t.Fatalf("want ErrTooSmall, got %v", err)
	}
}

// Exactly at the floor is accepted; one byte under is not.
func TestParseMinimumBoundary(t *testing.T) {
	if _, err := policy.Parse(`{"version":1,"containers":{"a":{"maxBytes":268435456}}}`); err != nil {
		t.Fatalf("256MiB should be accepted: %v", err)
	}
	if _, err := policy.Parse(`{"version":1,"containers":{"a":{"maxBytes":268435455}}}`); err == nil {
		t.Fatal("256MiB-1 should be rejected")
	}
}
