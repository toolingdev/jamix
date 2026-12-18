// jamix lets an AI agent help run a Behringer WING mixing console: it reads
// the console, makes small checked changes, records and measures audio, and
// keeps a record. It speaks MCP over stdin/stdout.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"time"
)

func main() {
	home, _ := os.UserHomeDir()
	defaultDir := filepath.Join(home, "jamix")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if code, ok := command(ctx, os.Args[1:], defaultDir); ok {
		os.Exit(code)
	}
	console := flag.String("console", os.Getenv("JAMIX_CONSOLE"), "console IP address (WING: Setup, Network). Empty: the one \"jamix setup\" saved, else the agent can look for one with the discover tool")
	modeFlag := flag.String("mode", os.Getenv("JAMIX_MODE"), "readonly or full. Empty: the one \"jamix setup\" or \"jamix mode\" saved, else readonly")
	dir := flag.String("dir", defaultDir, "folder for console copies, recordings, snapshots, settings and the change log")
	ffmpeg := flag.String("ffmpeg", "", "path to ffmpeg, if it is not next to jamix or on the PATH (needed for the listening tools)")
	check := flag.Bool("check", false, "connect to the console, print what it says, and exit")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Usage = func() {
		fmt.Fprint(os.Stderr, "jamix "+version+": a Behringer WING server for AI agents (MCP over stdio)\n\nFirst time:   jamix setup\nChange mode:  jamix mode readonly | full\nLive analyzer: jamix analyzer\nAn AI app starts it with no arguments; these flags override the saved settings:\n\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *showVersion {
		fmt.Println("jamix", version)
		return
	}
	saved := loadSettings(*dir)
	if *console == "" {
		*console = saved.Console
	}
	if *modeFlag == "" {
		*modeFlag = saved.Mode
	}
	mode, err := parseMode(*modeFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if *check {
		os.Exit(runCheck(ctx, *console))
	}
	s, err := NewServer(*dir, mode, *console, *ffmpeg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "jamix:", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "jamix %s: mode %s, files in %s\n", version, mode, *dir)
	if err := s.serve(ctx, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "jamix:", err)
		os.Exit(1)
	}
}

func runCheck(ctx context.Context, addr string) int {
	if addr == "" {
		found := discover(discoverTargets(), time.Second)
		if len(found) == 0 {
			fmt.Println("No console answered on this network. Try: jamix --check --console <ip>")
			return 1
		}
		for _, id := range found {
			fmt.Printf("Found %s at %s (%s, firmware %s)\n", id.Name, id.IP, id.Model, id.Firmware)
		}
		addr = found[0].IP
	}
	c, err := OpenConsole(addr)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	id, err := c.Hello(ctx)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	fmt.Printf("Connected: %s, model %s, firmware %s, serial %s\n", id.Name, id.Model, id.Firmware, id.Serial)
	leaves, err := c.Walk(ctx)
	if err != nil {
		fmt.Println("Reading the console's settings failed:", err)
		return 1
	}
	fmt.Printf("The console lists %d settings. Reading works.\n", len(leaves))
	return 0
}
