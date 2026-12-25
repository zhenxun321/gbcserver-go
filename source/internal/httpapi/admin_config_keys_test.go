package httpapi

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func TestAdminHTMLAndConfigJSKeysMatchBackendWhitelist(t *testing.T) {
	htmlPath := filepath.Join("..", "..", "web", "admin.html")
	htmlBytes, err := os.ReadFile(htmlPath)
	if err != nil {
		t.Fatalf("read admin.html failed: %v", err)
	}

	specialAllowed := map[string]struct{}{
		"adminPassword":     {},
		"mailProvider":      {},
		"mailApiKey":        {},
		"mailWebhookUrl":    {},
		"mailWebhookSecret": {},
		"cfDeployHookURL":   {},
		"cfGithubRepo":      {},
		"cfGithubBranch":    {},
		"cfGithubToken":     {},
	}

	dataKeyRe := regexp.MustCompile(`data-key="([^"]+)"`)
	matches := dataKeyRe.FindAllStringSubmatch(string(htmlBytes), -1)
	if len(matches) == 0 {
		t.Fatalf("expected data-key attributes in admin.html")
	}

	htmlKeys := make(map[string]struct{}, len(matches))
	for _, m := range matches {
		key := m[1]
		htmlKeys[key] = struct{}{}
		_, editable := adminEditableConfigKeys[key]
		_, readOnly := adminReadOnlyConfigKeys[key]
		_, special := specialAllowed[key]
		if !editable && !readOnly && !special {
			t.Errorf("admin.html contains unsupported data-key %q not present in adminEditableConfigKeys/adminReadOnlyConfigKeys", key)
		}
	}

	for key := range adminEditableConfigKeys {
		if _, ok := htmlKeys[key]; !ok {
			t.Errorf("adminEditableConfigKeys contains %q which is missing from admin.html", key)
		}
	}

	jsPath := filepath.Join("..", "..", "web", "admin-config.js")
	jsBytes, err := os.ReadFile(jsPath)
	if err != nil {
		t.Fatalf("read admin-config.js failed: %v", err)
	}
	clearableBlockRe := regexp.MustCompile(`const clearableConfigKeys = new Set\(\[([\s\S]*?)\]\);`)
	blockMatch := clearableBlockRe.FindStringSubmatch(string(jsBytes))
	if len(blockMatch) < 2 {
		t.Fatalf("could not locate clearableConfigKeys in admin-config.js")
	}
	keyTokenRe := regexp.MustCompile(`'([^']+)'`)
	for _, m := range keyTokenRe.FindAllStringSubmatch(blockMatch[1], -1) {
		key := m[1]
		_, editable := adminEditableConfigKeys[key]
		_, special := specialAllowed[key]
		if !editable && !special {
			t.Errorf("admin-config.js clearableConfigKeys contains unsupported key %q not in adminEditableConfigKeys", key)
		}
	}
}
