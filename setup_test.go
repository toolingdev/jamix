package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupSavesSettingsAndAddsAgentEntry(t *testing.T) {
	f := newFakeWing(t)
	dir := t.TempDir()
	cfg := filepath.Join(t.TempDir(), "claude_desktop_config.json")
	os.WriteFile(cfg, []byte(`{"theme":"dark","mcpServers":{"other":{"command":"x"}}}`), 0o644)
	var out strings.Builder
	addr := fmt.Sprintf("127.0.0.1:%d", f.oscPort())
	if code := runSetup(context.Background(), setupOpts{Dir: dir, Console: addr, AgentConfig: cfg, Out: &out}); code != 0 {
		t.Fatalf("setup failed (%d): %s", code, out.String())
	}
	for _, want := range []string{"Test WING", "Connected", "Mode: readonly", "jamix was added"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("setup output should mention %q:\n%s", want, out.String())
		}
	}
	if st := loadSettings(dir); st.Console != addr || st.Mode != "readonly" {
		t.Fatalf("settings: %+v", st)
	}
	var got map[string]any
	b, _ := os.ReadFile(cfg)
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	servers := got["mcpServers"].(map[string]any)
	if got["theme"] != "dark" || servers["other"] == nil || servers["jamix"] == nil {
		t.Fatalf("the agent's other settings must survive: %s", b)
	}
	if old, _ := os.ReadFile(cfg + ".before-jamix"); !strings.Contains(string(old), `"other"`) {
		t.Fatal("no backup of the agent's settings")
	}

	// the mode command changes only the mode
	out.Reset()
	if code := runMode(dir, "full", &out); code != 0 || !strings.Contains(out.String(), "Mode is now full") {
		t.Fatalf("mode: %s", out.String())
	}
	if st := loadSettings(dir); st.Console != addr || st.Mode != "full" {
		t.Fatalf("settings after mode: %+v", st)
	}
	// running setup again keeps the saved console and mode
	out.Reset()
	if code := runSetup(context.Background(), setupOpts{Dir: dir, NoAgent: true, Out: &out}); code != 0 || !strings.Contains(out.String(), "Mode: full") {
		t.Fatalf("second setup: %s", out.String())
	}
	if code := runMode(dir, "service", &out); code == 0 {
		t.Fatal("a mode that no longer exists was accepted")
	}
	if code := runMode(dir, "everything", &out); code == 0 {
		t.Fatal("an unknown mode was accepted")
	}
}

func TestSetupDoesNotSaveAnUnreachableConsole(t *testing.T) {
	dir := t.TempDir()
	var out strings.Builder
	code := runSetup(context.Background(), setupOpts{Dir: dir, Console: "127.0.0.1:9", NoAgent: true, Out: &out})
	if code == 0 || !strings.Contains(out.String(), "Nothing was saved") {
		t.Fatalf("expected a clear failure: %s", out.String())
	}
	if _, err := os.Stat(settingsFile(dir)); err == nil {
		t.Fatal("settings were saved for a console that did not answer")
	}
}

func TestSetupAsksForTheAddressWhenNoneIsFound(t *testing.T) {
	f := newFakeWing(t)
	dir := t.TempDir()
	var out strings.Builder
	in := bufio.NewReader(strings.NewReader(fmt.Sprintf("127.0.0.1:%d\n", f.oscPort())))
	code := runSetup(context.Background(), setupOpts{Dir: dir, NoAgent: true, Out: &out, Ask: in, Targets: []string{}})
	if code != 0 || !strings.Contains(out.String(), "Connected") {
		t.Fatalf("typed address: %s", out.String())
	}
	out.Reset()
	if code := runSetup(context.Background(), setupOpts{Dir: t.TempDir(), NoAgent: true, Out: &out, Targets: []string{}}); code == 0 || !strings.Contains(out.String(), "jamix setup --console") {
		t.Fatalf("no console, nobody to ask: %s", out.String())
	}
}

func TestAgentConfigThatIsNotJSONIsLeftAlone(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "c.json")
	os.WriteFile(cfg, []byte("{broken"), 0o644)
	if err := addToAgentConfig(cfg, "/x/jamix"); err == nil {
		t.Fatal("expected an error")
	}
	if b, _ := os.ReadFile(cfg); string(b) != "{broken" {
		t.Fatal("a broken settings file was overwritten")
	}
}

func TestModeNames(t *testing.T) {
	for in, want := range map[string]Mode{"": ModeReadOnly, "read-only": ModeReadOnly, "ReadOnly": ModeReadOnly, "full": ModeFull, "FULL": ModeFull} {
		if got, err := parseMode(in); err != nil || got != want {
			t.Fatalf("parseMode(%q) = %v, %v", in, got, err)
		}
	}
}

func TestFFmpegInJamixFolderIsFound(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
	p := filepath.Join(dir, "bin", exeName("ffmpeg"))
	os.WriteFile(p, []byte("x"), 0o755)
	if got := findFFmpeg("", dir); got != p {
		t.Fatalf("got %s", got)
	}
	if got := findFFmpeg("/given/ffmpeg", dir); got != "/given/ffmpeg" {
		t.Fatalf("got %s", got)
	}
}
