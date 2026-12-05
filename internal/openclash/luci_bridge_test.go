// SPDX-License-Identifier: GPL-3.0-only

package openclash

import (
	"encoding/json"
	"strings"
	"testing"

	"daed-next/internal/subfetch"
)

func TestRPCListIncludesLuCIMethods(t *testing.T) {
	var out strings.Builder
	if err := RPC([]string{"list"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("RPC list failed: %v", err)
	}
	var methods map[string]map[string]string
	if err := json.Unmarshal([]byte(out.String()), &methods); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	for _, name := range []string{subfetch.Method, "core_logs", "list_openclash_configs", "read_openclash_config", luciStatusMethod, luciServiceMethod} {
		if _, ok := methods[name]; !ok {
			t.Errorf("method %q not advertised in rpcd list", name)
		}
	}
}

func TestLuciServiceRejectsInvalidInput(t *testing.T) {
	tests := []struct{ target, action string }{
		{"bogus", "start"},
		{"panel", "rm -rf /"},
		{"core", ""},
	}
	for _, tc := range tests {
		res := luciService(tc.target, tc.action)
		if ok, _ := res["ok"].(bool); ok {
			t.Errorf("luciService(%q, %q) unexpectedly succeeded", tc.target, tc.action)
		}
	}
}

func TestRPCStatusCall(t *testing.T) {
	var out strings.Builder
	in := strings.NewReader("{}")
	if err := RPC([]string{"call", luciStatusMethod}, in, &out); err != nil {
		t.Fatalf("RPC status call failed: %v", err)
	}
	var st map[string]any
	if err := json.Unmarshal([]byte(out.String()), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if _, ok := st["panelVersion"]; !ok {
		t.Error("status response missing panelVersion")
	}
	if _, ok := st["checks"]; !ok {
		t.Error("status response missing checks")
	}
	if _, ok := st["logs"]; !ok {
		t.Error("status response missing logs")
	}
}
