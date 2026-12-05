package core

// =============================================================================
// ESSENTIAL PROCESS:
// Unit tests verifying ApplyUpdates delta merging and RedactValue secret masking.
//
// DATA FLOW:
// 1. Input: Sample current ConfigMap, delta updates, and sensitive keys.
// 2. Logic: Executes ApplyUpdates and RedactValue and validates outputs.
// 3. Output: Go testing assertions for merged map state and redaction.
//
// KEY PARAMETERS:
// - ApplyUpdates, RedactValue: Pure configuration helpers under src/core.
// =============================================================================

import (
	"testing"

	"github.com/Bastien-Antigravity/config-server/src/models"
)

// -----------------------------------------------------------------------------

func TestApplyUpdates(t *testing.T) {
	current := models.ConfigMap{
		"section1": {
			"keyA": "valA",
			"keyB": "valB",
		},
		"section2": {
			"keyC": "valC",
		},
	}

	updates := models.ConfigMap{
		"section1": {
			"keyB": "valB_updated",
			"keyD": "valD_new",
		},
		"section3": {
			"keyE": "valE",
		},
	}

	merged := ApplyUpdates(current, updates)

	if current["section1"]["keyB"] != "valB" {
		t.Fatalf("current map was mutated in-place")
	}
	if merged["section1"]["keyB"] != "valB_updated" {
		t.Fatalf("expected updated value valB_updated, got %s", merged["section1"]["keyB"])
	}
	if merged["section1"]["keyA"] != "valA" {
		t.Fatalf("expected untouched keyA to remain valA, got %s", merged["section1"]["keyA"])
	}
	if merged["section1"]["keyD"] != "valD_new" {
		t.Fatalf("expected keyD to be valD_new, got %s", merged["section1"]["keyD"])
	}
	if merged["section2"]["keyC"] != "valC" {
		t.Fatalf("expected section2 to remain valC, got %s", merged["section2"]["keyC"])
	}
	if merged["section3"]["keyE"] != "valE" {
		t.Fatalf("expected section3 keyE to be valE, got %s", merged["section3"]["keyE"])
	}

	delUpdates := models.ConfigMap{
		"section1": {
			"keyA": "__DELETED__",
		},
	}
	delMerged := ApplyUpdates(merged, delUpdates)
	if _, exists := delMerged["section1"]["keyA"]; exists {
		t.Fatalf("expected keyA to be deleted via __DELETED__ sentinel")
	}
	if delMerged["section1"]["keyB"] != "valB_updated" {
		t.Fatalf("expected keyB to remain valB_updated, got %s", delMerged["section1"]["keyB"])
	}
}

// -----------------------------------------------------------------------------

func TestRedactValue(t *testing.T) {
	cases := []struct {
		key      string
		val      string
		expected string
	}{
		{"host", "127.0.0.1", "127.0.0.1"},
		{"port", "5432", "5432"},
		{"db_password", "supersecret", "[REDACTED]"},
		{"jwt_secret", "my-jwt", "[REDACTED]"},
		{"bot_token", "12345:ABC", "[REDACTED]"},
		{"openai_api_key", "sk-123", "[REDACTED]"},
		{"rsa_private_key", "-----BEGIN...", "[REDACTED]"},
		{"any_key", "ENC(AES256:abcdef)", "[REDACTED]"},
	}

	for _, tc := range cases {
		if got := RedactValue(tc.key, tc.val); got != tc.expected {
			t.Fatalf("RedactValue(%q, %q) = %q, want %q", tc.key, tc.val, got, tc.expected)
		}
	}
}
