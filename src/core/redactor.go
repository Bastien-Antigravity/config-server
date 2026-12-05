package core

// =============================================================================
// ESSENTIAL PROCESS:
// Performs secret redaction for audit logging and structural delta merging between
// configuration maps while preserving immutability of existing sections.
//
// DATA FLOW:
// 1. Input: Sensitive key/value pairs or current ConfigMap + delta updates.
// 2. Logic: Redacts secrets on logs and clones only mutated sections in ApplyUpdates.
// 3. Output: Redacted display strings or newly allocated merged ConfigMap.
//
// KEY PARAMETERS:
// - RedactValue: Masks ENC(...) and credential keys prior to logging.
// - ApplyUpdates: Structural-sharing delta merge supporting "__DELETED__" sentinel.
// =============================================================================

import (
	"strings"

	"github.com/Bastien-Antigravity/config-server/src/models"
)

// -----------------------------------------------------------------------------

// RedactValue masks sensitive configuration values (e.g. ENC(...) tokens,
// passwords, secrets, API keys) before writing audit or debug logs.
func RedactValue(key, value string) string {
	if strings.HasPrefix(value, "ENC(") {
		return "[REDACTED]"
	}
	lowerKey := strings.ToLower(key)
	if strings.Contains(lowerKey, "password") ||
		strings.Contains(lowerKey, "secret") ||
		strings.Contains(lowerKey, "token") ||
		strings.Contains(lowerKey, "private_key") ||
		strings.Contains(lowerKey, "api_key") {
		return "[REDACTED]"
	}
	return value
}

// -----------------------------------------------------------------------------

// ApplyUpdates performs an efficient granular merge between current configuration
// and incoming updates, cloning only the touched sections while structurally sharing untouched sections.
// It also supports key deletions via the "__DELETED__" sentinel value.
func ApplyUpdates(current, updates models.ConfigMap) models.ConfigMap {
	newConf := make(models.ConfigMap, len(current)+len(updates))
	for sec, kv := range current {
		newConf[sec] = kv
	}

	for section, kv := range updates {
		existingSec := newConf[section]
		clonedSec := make(map[string]string, len(existingSec)+len(kv))
		for k, v := range existingSec {
			clonedSec[k] = v
		}
		for k, v := range kv {
			if v == "__DELETED__" {
				delete(clonedSec, k)
			} else {
				clonedSec[k] = v
			}
		}
		if len(clonedSec) == 0 {
			delete(newConf, section)
		} else {
			newConf[section] = clonedSec
		}
	}
	return newConf
}
