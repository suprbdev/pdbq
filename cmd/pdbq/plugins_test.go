package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/suprbdev/pdbq/internal/plugintest"
)

func pluginConfig(t *testing.T, path, sha256, disabled string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "pdbq.yaml")
	config := fmt.Sprintf("auth: {mode: none}\nroles: {switch: false}\nplugins:\n  disabled: [%s]\n  load:\n    - {path: %q, sha256: %q, allow: [tags, names, request]}\n", disabled, path, sha256)
	if err := os.WriteFile(file, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestPluginsCommands(t *testing.T) {
	e := plugintest.Guard(t)
	out, err := runCLI(t, "plugins", "list", "--config", pluginConfig(t, e.Path, e.SHA256, ""))
	if err != nil {
		t.Fatal(err)
	}
	want := `guard                priority=300  enabled  hooks: tags, names, request; loaded: version="1.0.0" allow=tags,names,request sha256=` + e.SHA256
	if !strings.Contains(out, "smart_comments") || !strings.Contains(out, want) {
		t.Errorf("list:\n%s\nlacks %s", out, want)
	}
	out, err = runCLI(t, "plugins", "list", "--config", pluginConfig(t, e.Path, e.SHA256, "guard, postgis"))
	if err != nil || !strings.Contains(out, "guard                priority=300  disabled") {
		t.Errorf("disabled plugin: %v\n%s", err, out)
	}
	out, err = runCLI(t, "plugins", "inspect", e.Path)
	if err != nil || !strings.Contains(out, "sha256: "+e.SHA256) || !strings.Contains(out, "in pdbq: [all_rows_field]") {
		t.Errorf("inspect: %v\n%s", err, out)
	}
}

func TestConfigValidateReadsPlugins(t *testing.T) {
	e := plugintest.Guard(t)
	for _, tc := range []struct{ name, config, want string }{
		{"valid", pluginConfig(t, e.Path, e.SHA256, "guard"), ""},
		{"hash", pluginConfig(t, e.Path, strings.Repeat("0", 64), ""), "plugin.yaml has the hash"},
		{"unknown disabled plugin", pluginConfig(t, e.Path, e.SHA256, "gard"), `unknown plugin "gard", did you mean "guard"?`},
		{"entry", pluginConfig(t, "", e.SHA256, ""), "plugins.load[0].path is required"},
	} {
		_, err := runCLI(t, "config", "validate", "--config", tc.config)
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
}
