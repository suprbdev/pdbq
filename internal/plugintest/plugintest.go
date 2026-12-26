// Package plugintest provides a plugin for tests of loaded plugins.
package plugintest

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/suprbdev/pdbcore/confx"
)

const manifest = `api: 1
name: guard
version: 1.0.0
products: [pdbq]
module: {file: plugin.wasm, sha256: MODULE_HASH}
tags:
  - {column: "*.item.secret", tags: ["@omit"]}
  - {table: "*.internal_*", tags: ["@behavior -contract:public"]}
names:
  pdbq: [all_rows_field]
request:
  claims: [tenant]
  headers: [X-Plugin]
  settings: [app.tenant]
`

var (
	mu     sync.Mutex
	module []byte
)

// Guard writes the plugin of testdata/guard to a directory and returns the
// configuration that loads it: it hides item.secret and leaves internal_
// tables out of the contract public, adds _v1 to all-rows fields, and has a
// request hook. replace holds pairs of old and new text of its plugin.yaml.
func Guard(tb testing.TB, replace ...string) confx.PluginEntry {
	tb.Helper()
	dir := tb.TempDir()
	code := build(tb)
	yaml := strings.NewReplacer(append(replace, "MODULE_HASH", hash(code))...).Replace(manifest)
	for name, b := range map[string][]byte{"plugin.yaml": []byte(yaml), "plugin.wasm": code} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			tb.Fatal(err)
		}
	}
	return confx.PluginEntry{Path: dir, SHA256: hash([]byte(yaml)), Allow: []string{"tags", "names", "request"}}
}

func build(tb testing.TB) []byte {
	mu.Lock()
	defer mu.Unlock()
	if module != nil {
		return module
	}
	out := filepath.Join(tb.TempDir(), "plugin.wasm")
	cmd := exec.Command("go", "build", "-buildmode=c-shared", "-o", out, "github.com/suprbdev/pdbq/internal/plugintest/testdata/guard")
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if msg, err := cmd.CombinedOutput(); err != nil {
		tb.Fatalf("build the plugin: %v\n%s", err, msg)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		tb.Fatal(err)
	}
	module = b
	return b
}

func hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
