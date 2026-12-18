package main

// Getting started without editing files by hand: "jamix setup" finds the
// console, remembers it, looks for ffmpeg and adds jamix to the AI app.
// "jamix mode <name>" switches between readonly and full.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Settings is what setup remembers, in <dir>/settings.json. Flags and
// environment variables given at start win over it.
type Settings struct {
	Console string `json:"console"`
	Mode    string `json:"mode"`
}

func settingsFile(dir string) string { return filepath.Join(dir, "settings.json") }

func loadSettings(dir string) Settings {
	var s Settings
	if b, err := os.ReadFile(settingsFile(dir)); err == nil {
		json.Unmarshal(b, &s)
	}
	return s
}

func saveSettings(dir string, s Settings) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(s, "", "  ")
	return os.WriteFile(settingsFile(dir), append(b, '\n'), 0o644)
}

func exeName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// findFFmpeg looks where a download would have put it before falling back
// to the PATH: the given path, next to jamix, then jamix's own folder.
func findFFmpeg(given, dir string) string {
	if given != "" {
		return given
	}
	var places []string
	if exe, err := os.Executable(); err == nil {
		here := filepath.Dir(exe)
		places = append(places, filepath.Join(here, exeName("ffmpeg")), filepath.Join(here, "bin", exeName("ffmpeg")))
	}
	places = append(places, filepath.Join(dir, "bin", exeName("ffmpeg")))
	for _, p := range places {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return "ffmpeg"
}

var noFFmpeg = "ffmpeg was not found, and the listening tools need it. " + ffmpegHowTo() + " Everything else in jamix works without it."

func ffmpegHowTo() string {
	switch runtime.GOOS {
	case "windows":
		return "To add it: open PowerShell and run: winget install ffmpeg  (then restart the AI app). Or put ffmpeg.exe in the same folder as jamix.exe."
	case "darwin":
		return "To add it: put the ffmpeg program in the same folder as jamix, or run: brew install ffmpeg"
	}
	return "To add it: put the ffmpeg program in the same folder as jamix, or install the ffmpeg package (for example: sudo apt install ffmpeg)."
}

// claudeDesktopConfig is where Claude Desktop keeps its MCP servers, or ""
// if Claude Desktop does not seem to be installed.
func claudeDesktopConfig() string {
	var dir string
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "windows":
		if a := os.Getenv("APPDATA"); a != "" {
			dir = filepath.Join(a, "Claude")
		}
	case "darwin":
		dir = filepath.Join(home, "Library", "Application Support", "Claude")
	default:
		dir = filepath.Join(home, ".config", "Claude")
	}
	if dir == "" {
		return ""
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return ""
	}
	return filepath.Join(dir, "claude_desktop_config.json")
}

// addToAgentConfig puts a "jamix" entry into an MCP servers file, keeping
// everything else in it. The old file is kept beside it once, as a backup.
func addToAgentConfig(file, exe string) error {
	cfg := map[string]any{}
	b, err := os.ReadFile(file)
	switch {
	case err == nil && len(strings.TrimSpace(string(b))) > 0:
		if err := json.Unmarshal(b, &cfg); err != nil {
			return fmt.Errorf("%s is not valid JSON, so it was left alone: %w", file, err)
		}
		if _, err := os.Stat(file + ".before-jamix"); err != nil {
			if err := os.WriteFile(file+".before-jamix", b, 0o644); err != nil {
				return err
			}
		}
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return err
	}
	servers, _ := cfg["mcpServers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	servers["jamix"] = map[string]any{"command": exe, "args": []string{}}
	cfg["mcpServers"] = servers
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(cfg); err != nil {
		return err
	}
	return os.WriteFile(file, []byte(buf.String()), 0o644)
}

// interactive: a person started jamix in a window, not an AI app.
func interactive() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

type setupOpts struct {
	Dir, Console, Mode string
	NoAgent            bool
	AgentConfig        string        // "" = Claude Desktop's, if installed
	Ask                *bufio.Reader // nil: never ask questions
	Out                io.Writer
	Targets            []string // where to look for consoles; nil = this network
}

func runSetup(ctx context.Context, o setupOpts) int {
	say := func(f string, a ...any) { fmt.Fprintf(o.Out, f+"\n", a...) }
	say("jamix %s setup\n", version)
	st := loadSettings(o.Dir)

	// 1. the console
	addr := o.Console
	if addr == "" {
		addr = st.Console
	}
	if addr == "" {
		say("Looking for a WING on this network...")
		targets := o.Targets
		if targets == nil {
			targets = discoverTargets()
		}
		found := discover(targets, 1500*time.Millisecond)
		for _, id := range found {
			say("  found %s at %s (%s, firmware %s)", id.Name, id.IP, id.Model, id.Firmware)
		}
		switch {
		case len(found) == 1:
			addr = found[0].IP
		case len(found) > 1:
			say("More than one console answered.")
		default:
			say("No console answered. Is it on, and on the same network as this computer?")
		}
		if addr == "" && o.Ask != nil {
			say("On the WING press Setup, then Network, and type the IP address shown there (or press Enter to stop):")
			line, _ := o.Ask.ReadString('\n')
			addr = strings.TrimSpace(line)
		}
		if addr == "" {
			say("\nNot set up yet. On the WING: Setup, Network shows its address. Then run:  jamix setup --console <that address>")
			return 1
		}
	}
	c, err := OpenConsole(addr)
	if err == nil {
		defer c.Close()
		cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		var id identity
		id, err = c.Hello(cctx)
		cancel()
		if err == nil {
			say("Console: %s (%s, firmware %s) at %s. Connected.", id.Name, id.Model, id.Firmware, addr)
		}
	}
	if err != nil {
		say("Could not reach a console at %s: %v", addr, err)
		say("Check the address (WING: Setup, Network) and that Setup, Remote allows OSC. Nothing was saved.")
		return 1
	}

	// 2. the mode
	modeText := o.Mode
	if modeText == "" {
		modeText = st.Mode
	}
	mode, err := parseMode(modeText)
	if err != nil {
		say("%v", err)
		return 2
	}
	if err := saveSettings(o.Dir, Settings{Console: addr, Mode: string(mode)}); err != nil {
		say("Could not save the settings: %v", err)
		return 1
	}
	say("Mode: %s. %s", mode, modeMeans(mode))
	say("Files (console copies, recordings, change log): %s", o.Dir)

	// 3. listening
	if _, err := exec.LookPath(findFFmpeg("", o.Dir)); err == nil {
		say("Listening tools: ready (ffmpeg found).")
	} else {
		say("Listening tools: not ready. %s", noFFmpeg)
	}

	// 4. the AI app
	exe, _ := os.Executable()
	if !o.NoAgent {
		file := o.AgentConfig
		if file == "" {
			file = claudeDesktopConfig()
		}
		if file != "" {
			if err := addToAgentConfig(file, exe); err != nil {
				say("Could not add jamix to Claude Desktop: %v", err)
			} else {
				say("Claude Desktop: jamix was added. Quit Claude Desktop completely and open it again.")
			}
		} else {
			say("Claude Desktop was not found on this computer.")
		}
		say("Claude Code: run this once:  claude mcp add jamix -- \"%s\"", exe)
		say("Any other AI app: add an MCP server whose command is  %s  (no arguments needed).", exe)
	}
	say("\nDone. Then ask your AI: \"Use jamix. Read the playbook, then tell me what is muted and which channel is which.\"")
	say("To let it make changes later, run:  jamix mode full")
	say("To see the console's sound live in your browser, run:  jamix analyzer")
	return 0
}

func modeMeans(m Mode) string {
	switch m {
	case ModeFull:
		return "The AI can change everything on the console, including routing and scene recall."
	}
	return "The AI can look and listen but cannot change anything on the console."
}

func runMode(dir, name string, out io.Writer) int {
	st := loadSettings(dir)
	if name == "" {
		m, _ := parseMode(st.Mode)
		fmt.Fprintf(out, "Mode: %s. %s\nChange it with:  jamix mode readonly | full\n", m, modeMeans(m))
		return 0
	}
	m, err := parseMode(name)
	if err != nil {
		fmt.Fprintln(out, err)
		return 2
	}
	st.Mode = string(m)
	if err := saveSettings(dir, st); err != nil {
		fmt.Fprintln(out, "Could not save:", err)
		return 1
	}
	fmt.Fprintf(out, "Mode is now %s. %s\nRestart your AI app so it picks this up.\n", m, modeMeans(m))
	return 0
}

// command handles "jamix setup", "jamix mode" and "jamix analyzer"; ok is false for anything else.
func command(ctx context.Context, args []string, defaultDir string) (code int, ok bool) {
	if len(args) == 0 {
		if !interactive() {
			return 0, false
		}
		// started by a double-click or bare in a terminal: there is no AI
		// app on the other end, so do the helpful thing
		args = []string{"setup"}
	}
	switch args[0] {
	case "setup":
		fs := flag.NewFlagSet("jamix setup", flag.ExitOnError)
		console := fs.String("console", "", "console IP address; empty: search this network")
		mode := fs.String("mode", "", "readonly (default) or full")
		dir := fs.String("dir", defaultDir, "folder for jamix's files")
		noAgent := fs.Bool("no-agent", false, "do not add jamix to an AI app")
		fs.Parse(args[1:])
		o := setupOpts{Dir: *dir, Console: *console, Mode: *mode, NoAgent: *noAgent, Out: os.Stdout}
		if interactive() {
			o.Ask = bufio.NewReader(os.Stdin)
		}
		code = runSetup(ctx, o)
		if o.Ask != nil && runtime.GOOS == "windows" {
			fmt.Print("\nPress Enter to close this window.")
			o.Ask.ReadString('\n')
		}
		return code, true
	case "mode":
		fs := flag.NewFlagSet("jamix mode", flag.ExitOnError)
		dir := fs.String("dir", defaultDir, "folder for jamix's files")
		name := ""
		rest := args[1:]
		if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
			name, rest = rest[0], rest[1:]
		}
		fs.Parse(rest)
		return runMode(*dir, name, os.Stdout), true
	case "analyzer":
		return runAnalyzer(ctx, args[1:], defaultDir, os.Stdout), true
	}
	return 0, false
}
