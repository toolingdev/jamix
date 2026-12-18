package main

// The tools an agent gets, and the Server that holds what they share.

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed PLAYBOOK.md
var playbook string

type Server struct {
	Dir     string // where copies, recordings, snapshots and the change log live
	Mode    Mode
	Address string // console address, may be empty until discover is used
	FFmpeg  string

	NativePort int                          // the console's native-protocol port; 0 means the usual 2222
	liveArgs   func(device string) []string // tests swap the live-listening command

	mu      sync.Mutex
	console *Console
	log     *changeLog
	writing map[string]chan struct{} // recordings being written right now
}

func NewServer(dir string, mode Mode, address, ffmpeg string) (*Server, error) {
	for _, sub := range []string{"copies", "recordings", "snapshots"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			return nil, err
		}
	}
	ffmpeg = findFFmpeg(ffmpeg, dir)
	return &Server{Dir: dir, Mode: mode, Address: address, FFmpeg: ffmpeg, log: &changeLog{file: filepath.Join(dir, "changes.log")}}, nil
}

func (s *Server) instructions() string {
	return "jamix connects you to a Behringer WING mixing console: read any setting, make small checked changes, record and measure audio, keep console copies and build snapshot files. " +
		"Call the playbook tool before your first change and follow it. Current mode: " + string(s.Mode) + " (set by the owner; you cannot change it). " +
		"Every change is read back from the console and logged. Speak to the operator in plain words; they may not be an audio expert."
}

func (s *Server) cons() (*Console, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.console != nil {
		return s.console, nil
	}
	c, err := OpenConsole(s.Address)
	if err != nil {
		return nil, err
	}
	s.console = c
	return c, nil
}

var fileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,80}$`)

// file resolves a name inside one of the data folders. Names never leave it.
func (s *Server) file(sub, name, ext string) (string, error) {
	name = strings.TrimSuffix(strings.TrimSpace(name), ext)
	if !fileName.MatchString(name) || strings.Contains(name, "..") {
		return "", fmt.Errorf("%q is not a usable file name (letters, digits, spaces, dots, dashes, underscores)", name)
	}
	return filepath.Join(s.Dir, sub, name+ext), nil
}

func stamp() string { return time.Now().Format("2006-01-02_150405") }

func decode(args json.RawMessage, into any) error {
	dec := json.NewDecoder(strings.NewReader(string(args)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("bad arguments: %w", err)
	}
	return nil
}

type reading struct {
	Path  string   `json:"path"`
	Text  string   `json:"text,omitempty"`
	Num   *float64 `json:"num,omitempty"`
	Error string   `json:"error,omitempty"`
}

type changeResult struct {
	Path   string `json:"path"`
	Before string `json:"before"`
	After  string `json:"after"`
	OK     bool   `json:"ok"`
	Note   string `json:"note,omitempty"`
	Error  string `json:"error,omitempty"`
}

// change is the one way jamix alters the console: rules, write, read back, log.
func (s *Server) change(ctx context.Context, c *Console, path string, want any, reason string) changeResult {
	res := changeResult{Path: path}
	entry := logEntry{Path: path, Asked: fmt.Sprint(want), Reason: reason}
	fail := func(err error) changeResult {
		res.Error, entry.Error = err.Error(), err.Error()
		entry.Before, entry.After = res.Before, res.After
		s.log.add(entry)
		return res
	}
	if err := checkPath(path); err != nil {
		return fail(err)
	}
	if err := checkChange(s.Mode, path); err != nil {
		return fail(err)
	}
	before, err := c.Get(ctx, path)
	if err != nil {
		return fail(err)
	}
	res.Before, res.After = before.s, before.s
	var after value
	if triggerPath(path) {
		// A trigger does its job and falls back to idle, so there is no
		// value to read back. The caller checks the matching state.
		if after, err = c.Trigger(ctx, path, want); err == nil {
			res.Note = "this is a trigger, not a setting: it was sent and the console did not refuse it. Read the matching state to confirm what it did."
		}
	} else {
		_, after, err = c.Write(ctx, path, want)
	}
	res.After = after.s
	if err != nil {
		return fail(err)
	}
	res.OK = true
	if res.Note != "" {
	} else if _, w, _, e := oscArg(before, want); e == nil && after.kind == 'f' && round1(after.f) != round1(w) {
		res.Note = "the console rounded to its nearest step"
	}
	entry.Before, entry.After, entry.OK = res.Before, res.After, true
	s.log.add(entry)
	return res
}

func (s *Server) tools() []tool {
	ro := map[string]any{"readOnlyHint": true}
	changes := map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": true}
	reason := str("Why, in a few plain words. Written to the change log.")
	return []tool{
		{Name: "playbook", Annotations: ro,
			Description: "How to act as a careful sound person with this console: what to check first, what never to do with people in the room, how to talk to the operator. Read it before your first change.",
			InputSchema: object(nil, map[string]any{}),
			run:         func(ctx context.Context, _ json.RawMessage) (any, error) { return playbook, nil }},

		{Name: "status", Annotations: ro,
			Description: "Which console jamix is connected to (model, name, firmware), the current mode (readonly or full), whether the console's own remote lock is on, and where files are kept. Call this first.",
			InputSchema: object(nil, map[string]any{}),
			run:         s.status},

		{Name: "discover", Annotations: ro,
			Description: "Look for WING consoles on this network. If jamix was started without a console address and exactly one console answers, jamix connects to it.",
			InputSchema: object(nil, map[string]any{}),
			run:         s.discover},

		{Name: "strips", Annotations: ro,
			Description: "Overview of the console's strips: name, muted or not, fader level. Use it to find which channel is whose microphone, and to check mutes before anything else when something cannot be heard.",
			InputSchema: object(nil, map[string]any{
				"kind":       map[string]any{"type": "string", "enum": []string{"ch", "aux", "bus", "main", "mtx", "dca", "mgrp", "all"}, "description": "Which strips. Default ch (the 40 input channels)."},
				"named_only": boolean("Only strips that have a name. Default true."),
			}),
			run: s.strips},

		{Name: "get", Annotations: ro,
			Description: "Read one or more settings by path, for example /ch/1/fdr, /ch/1/mute, /ch/1/peq/1g. Returns the console's display text and the number behind it.",
			InputSchema: object([]string{"paths"}, map[string]any{"paths": list(str("A console path."), "Up to 200 paths.")}),
			run:         s.get},

		{Name: "list", Annotations: ro,
			Description: "List what a node holds, with each setting's type, range or choices. Start at / or at a strip such as /ch/1, then go deeper (/ch/1/peq, /ch/1/dyn, /ch/1/send/1).",
			InputSchema: object([]string{"path"}, map[string]any{"path": str("A node path such as /ch/1 or /bus/3/send.")}),
			run:         s.list},

		{Name: "find", Annotations: ro,
			Description: "Search every setting path, and every strip name, for words. Example: \"ch/1 gate\" or \"pastor\". The first call walks the whole console and takes a few seconds.",
			InputSchema: object([]string{"query"}, map[string]any{"query": str("Words that must all appear in the path, or in a strip's name.")}),
			run:         s.find},

		{Name: "copy_console", Annotations: ro,
			Description: "Save a copy of every mix setting on the console to a file. Do this before a session of changes and whenever the operator approves a sound, so there is something to compare against and return to.",
			InputSchema: object(nil, map[string]any{
				"name": str("File name without extension. Default: the date and time."),
				"note": str("What this copy is: \"before service\", \"approved sermon sound\"."),
			}),
			run: s.copyConsole},

		{Name: "files", Annotations: ro,
			Description: "List the console copies, recordings and snapshot files jamix holds.",
			InputSchema: object(nil, map[string]any{}),
			run:         s.files},

		{Name: "diff", Annotations: ro,
			Description: "List the settings that differ between two console copies, or between a copy and the console right now. Answers \"what changed since it sounded good?\".",
			InputSchema: object([]string{"a"}, map[string]any{
				"a":      str("A console copy's name."),
				"b":      str("Another copy's name, or \"live\" for the console now. Default live."),
				"prefix": str("Only settings under this path, for example /ch/1."),
			}),
			run: s.diff},

		{Name: "set", Annotations: changes,
			Description: "Change one setting, read it back, and log it. Refused in readonly mode. In full mode nothing is refused, so follow the playbook: small steps, and no routing, phantom power or processor swaps on a live microphone.",
			InputSchema: object([]string{"path", "value", "reason"}, map[string]any{
				"path":   str("The setting's path."),
				"value":  anyValue("The new value in the console's own units (dB, Hz, 0/1, or a choice's name). \"-oo\" turns a fader off."),
				"reason": reason,
			}),
			run: s.set},

		{Name: "apply", Annotations: changes,
			Description: "Make several changes in order, each one checked, read back and logged like set. Stops at the first failure unless told otherwise. Use for a small named move (a speaker's EQ, a segment change), not for recalling a whole mix.",
			InputSchema: object([]string{"changes", "reason"}, map[string]any{
				"changes":    list(object([]string{"path", "value"}, map[string]any{"path": str("The setting's path."), "value": anyValue("The new value.")}), "Up to 100 changes."),
				"reason":     reason,
				"keep_going": boolean("Carry on after a failed change. Default false."),
			}),
			run: s.apply},

		{Name: "mute", Annotations: changes,
			Description: "Mute or unmute one strip and report the read-back. Strips: ch:3, bus:12, main:2, mtx:1, dca:4, mgrp:8.",
			InputSchema: object([]string{"strip", "muted", "reason"}, map[string]any{
				"strip":  str("The strip, such as ch:3."),
				"muted":  boolean("true to mute, false to unmute."),
				"reason": reason,
			}),
			run: s.mute},

		{Name: "recall", Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false},
			Description: "Recall a scene from the show that is open on the console, by its number in the show list. Full mode only. A recall can change every fader, mute and route at once, so use it in an empty room or after the operator has said yes to this exact scene. Take a copy_console first so the old state can be compared or rebuilt.",
			InputSchema: object([]string{"scene", "reason"}, map[string]any{"scene": map[string]any{"type": "integer", "minimum": 1, "description": "Scene number in the open show, starting at 1."}, "reason": reason}),
			run:         s.recall},

		{Name: "change_log", Annotations: ro,
			Description: "The most recent changes jamix made or was refused, with time, old and new value and reason.",
			InputSchema: object(nil, map[string]any{"count": num("How many entries. Default 30.")}),
			run:         s.changeLog},

		{Name: "audio_devices", Annotations: ro,
			Description: "List what this computer can record from (the console's USB audio, a stream output, a microphone). Needs ffmpeg.",
			InputSchema: object(nil, map[string]any{}),
			run:         s.audioDevices},

		{Name: "record", Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false},
			Description: "Record a few seconds from an audio device into a file, then measure it. This is how you hear: record the stream output or a console USB channel while the thing in question is sounding. Give several devices to record them at the same moment (one file each), for example a voice, an instrument and the stream together.",
			InputSchema: object([]string{"seconds"}, map[string]any{
				"device":  str("Exact device name from audio_devices."),
				"devices": list(str("Exact device name from audio_devices."), "Two to four devices to record at the same moment, instead of device."),
				"seconds": num("How long, 1 to 60. 15 to 30 seconds of the voice or instrument is usually enough."),
				"name":    str("File name without extension. Default: the date and time."),
			}),
			run: s.record},

		{Name: "measure", Annotations: ro,
			Description: "Measure a recording: peak, level while sounding, level in the gaps, loudness (LUFS), clipping, and tone as third-octave bands and five ranges (low, body, mid, presence, air). One result per channel.",
			InputSchema: object([]string{"file"}, map[string]any{
				"file":    str("A recording's name."),
				"channel": num("Only this channel (1-based). Default: all."),
			}),
			run: s.measure},

		{Name: "tempo", Annotations: ro,
			Description: "Estimate the tempo of a recording from its rhythm (a strummed guitar, drums, a click). Gives beats per minute and the length of one beat in milliseconds, which is what a delay effect's time should be set to. Says when it is only a guess.",
			InputSchema: object([]string{"file"}, map[string]any{
				"file":    str("A recording's name. Best: 20 to 30 seconds of the rhythm instrument alone."),
				"channel": num("Channel to use (1-based). Default 1."),
			}),
			run: s.tempo},

		{Name: "meters", Annotations: ro,
			Description: "Read the console's own meters for a few seconds: input and output level of each strip, how often its gate is open and its compressor is working. Works without the USB cable and shows channels that are not routed to any recording. Levels only: to hear tone or loudness, record.",
			InputSchema: object([]string{"strips"}, map[string]any{
				"strips":  list(str("A strip such as ch:1, bus:3, main:1, mtx:2 or dca:4."), "Up to 40 strips."),
				"seconds": num("How long to watch, 1 to 30. Default 3."),
			}),
			run: s.meters},

		{Name: "compare", Annotations: ro,
			Description: "Compare the tone and level of two recordings (or two channels): B minus A, range by range. Use it against a recording of a sound the operator approved.",
			InputSchema: object([]string{"a", "b"}, map[string]any{
				"a":         str("Recording A (the reference)."),
				"b":         str("Recording B."),
				"channel_a": num("Channel of A, 1-based. Default 1."),
				"channel_b": num("Channel of B, 1-based. Default 1."),
			}),
			run: s.compare},

		{Name: "build_snapshot", Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false},
			Description: "Write a WING snapshot file from a console copy, plus optional extra changes. It needs a \"frame\": any snapshot saved from this console (in WING Edit or on the console) and put in jamix's snapshots folder. jamix only writes the file; a person loads it. Untested on a real console until the owner has loaded one in an empty room.",
			InputSchema: object([]string{"frame", "copy", "name"}, map[string]any{
				"frame":           str("Name of the frame snapshot in the snapshots folder."),
				"copy":            str("Name of the console copy to take values from."),
				"name":            str("Name for the new snapshot file."),
				"changes":         list(object([]string{"path", "value"}, map[string]any{"path": str("The setting's path."), "value": anyValue("The value to store.")}), "Extra changes applied on top of the copy."),
				"keep_from_frame": list(str("A path prefix."), "Parts to leave as the frame has them, for example /io/out/USB."),
			}),
			run: s.buildSnapshot},
	}
}

func (s *Server) status(ctx context.Context, _ json.RawMessage) (any, error) {
	out := map[string]any{"jamix_version": version, "mode": s.Mode, "files_folder": s.Dir, "console_address": s.Address}
	switch s.Mode {
	case ModeReadOnly:
		out["mode_means"] = "Nothing on the console can be changed. The owner allows changes by running: jamix mode full, then restarting the AI app."
	case ModeFull:
		out["mode_means"] = "Everything the console lets a remote change, including routing and scene recall. Nothing is refused, so the playbook's rules for a room with people in it are yours to keep."
	}
	_, err := exec.LookPath(s.FFmpeg)
	out["listening_tools_ready"] = err == nil
	c, err := s.cons()
	if err != nil {
		out["console"] = err.Error()
		return out, nil
	}
	id, err := c.Hello(ctx)
	if err != nil {
		out["console"] = err.Error()
		return out, nil
	}
	out["console"] = id
	for _, p := range []string{"/$ctl/osc/ronly", "/$ctl/OSC/ronly"} {
		if v, err := c.Get(ctx, p); err == nil {
			out["console_remote_lock"] = v.f != 0
			if v.f != 0 {
				out["console_remote_lock_means"] = "The console ignores changes from the network (WING: Setup, Remote, OSC read only). Reading still works."
			}
			break
		}
	}
	return out, nil
}

func (s *Server) discover(ctx context.Context, _ json.RawMessage) (any, error) {
	found := discover(discoverTargets(), 900*time.Millisecond)
	out := map[string]any{"consoles": found}
	if len(found) == 0 {
		out["note"] = "No console answered. It may be off, on another network, or behind a router; then the owner runs: jamix setup --console <ip> (WING: Setup, Network shows the address)."
		return out, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Address == "" && len(found) == 1 {
		s.Address = found[0].IP
		out["note"] = "Connected to " + found[0].IP + "."
	} else if s.Address == "" {
		out["note"] = "More than one console answered; the owner picks one with --console <ip>."
	}
	return out, nil
}

func (s *Server) strips(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		Kind      string `json:"kind"`
		NamedOnly *bool  `json:"named_only"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if a.Kind == "" {
		a.Kind = "ch"
	}
	named := a.NamedOnly == nil || *a.NamedOnly
	c, err := s.cons()
	if err != nil {
		return nil, err
	}
	type row struct {
		Strip string `json:"strip"`
		Name  string `json:"name"`
		Muted *bool  `json:"muted,omitempty"`
		Fader string `json:"fader,omitempty"`
	}
	var refs []stripRef
	for _, r := range allStrips() {
		if a.Kind == "all" || r.Kind == a.Kind {
			refs = append(refs, r)
		}
	}
	if len(refs) == 0 {
		return nil, fmt.Errorf("kind %q: use ch, aux, bus, main, mtx, dca, mgrp or all", a.Kind)
	}
	rows := make([]row, len(refs))
	var wg sync.WaitGroup
	var failed error
	var fmu sync.Mutex
	for i, r := range refs {
		wg.Add(1)
		go func(i int, r stripRef) {
			defer wg.Done()
			rw := row{Strip: r.Kind + ":" + fmt.Sprint(r.N)}
			if v, err := c.Get(ctx, r.Path()+"/name"); err == nil {
				rw.Name = strings.TrimSpace(v.s)
			} else {
				fmu.Lock()
				failed = err
				fmu.Unlock()
			}
			if v, err := c.Get(ctx, r.Path()+"/mute"); err == nil {
				m := v.f != 0
				rw.Muted = &m
			}
			if r.Kind != "mgrp" {
				if v, err := c.Get(ctx, r.Path()+"/fdr"); err == nil {
					rw.Fader = v.s
				}
			}
			rows[i] = rw
		}(i, r)
	}
	wg.Wait()
	var out []row
	for _, r := range rows {
		if r.Muted == nil && r.Name == "" && r.Fader == "" {
			continue
		}
		if named && r.Name == "" {
			continue
		}
		out = append(out, r)
	}
	if len(out) == 0 && failed != nil {
		return nil, failed
	}
	return map[string]any{"strips": out, "note": "Mute groups and DCAs can also silence a channel: check kind mgrp and dca when a channel is unmuted but silent."}, nil
}

func (s *Server) get(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		Paths []string `json:"paths"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if len(a.Paths) == 0 || len(a.Paths) > 200 {
		return nil, errors.New("give 1 to 200 paths")
	}
	c, err := s.cons()
	if err != nil {
		return nil, err
	}
	out := make([]reading, len(a.Paths))
	var wg sync.WaitGroup
	for i, p := range a.Paths {
		wg.Add(1)
		go func(i int, p string) {
			defer wg.Done()
			out[i].Path = p
			v, err := c.Get(ctx, p)
			if err != nil {
				out[i].Error = err.Error()
				return
			}
			val := valOf(v)
			out[i].Text, out[i].Num = val.Text, val.Num
		}(i, p)
	}
	wg.Wait()
	return out, nil
}

func (s *Server) list(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		Path string `json:"path"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	c, err := s.cons()
	if err != nil {
		return nil, err
	}
	return c.Children(ctx, a.Path)
}

func (s *Server) find(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		Query string `json:"query"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	words := strings.Fields(strings.ToLower(a.Query))
	if len(words) == 0 {
		return nil, errors.New("give at least one word")
	}
	c, err := s.cons()
	if err != nil {
		return nil, err
	}
	leaves, err := c.Walk(ctx)
	if err != nil {
		return nil, err
	}
	match := func(s string) bool {
		s = strings.ToLower(s)
		for _, w := range words {
			if !strings.Contains(s, w) {
				return false
			}
		}
		return true
	}
	const limit = 60
	var paths []Leaf
	total := 0
	for _, l := range leaves {
		if match(l.Path) {
			total++
			if len(paths) < limit {
				paths = append(paths, l)
			}
		}
	}
	// strip names
	type named struct {
		Strip string `json:"strip"`
		Name  string `json:"name"`
		Path  string `json:"path"`
	}
	var names []named
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, r := range allStrips() {
		wg.Add(1)
		go func(r stripRef) {
			defer wg.Done()
			if v, err := c.Get(ctx, r.Path()+"/name"); err == nil && v.s != "" && match(v.s) {
				mu.Lock()
				names = append(names, named{r.Kind + ":" + fmt.Sprint(r.N), v.s, r.Path()})
				mu.Unlock()
			}
		}(r)
	}
	wg.Wait()
	sort.Slice(names, func(i, j int) bool { return names[i].Path < names[j].Path })
	out := map[string]any{"strips_by_name": names, "settings": paths, "settings_matched": total}
	if total > limit {
		out["note"] = fmt.Sprintf("Showing the first %d of %d settings; add a word to narrow it.", limit, total)
	}
	return out, nil
}

func (s *Server) copyConsole(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		Name string `json:"name"`
		Note string `json:"note"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if a.Name == "" {
		a.Name = stamp()
	}
	file, err := s.file("copies", a.Name, ".json")
	if err != nil {
		return nil, err
	}
	c, err := s.cons()
	if err != nil {
		return nil, err
	}
	d, err := c.TakeDump(ctx, a.Note)
	if err != nil {
		return nil, err
	}
	if err := d.Save(file); err != nil {
		return nil, err
	}
	out := map[string]any{"copy": strings.TrimSuffix(filepath.Base(file), ".json"), "settings": len(d.Values), "file": file}
	if len(d.Failed) > 0 {
		out["unreadable"] = len(d.Failed)
		out["note"] = "Some settings did not answer and are missing from this copy."
	}
	return out, nil
}

func (s *Server) files(ctx context.Context, _ json.RawMessage) (any, error) {
	out := map[string]any{"folder": s.Dir}
	for sub, ext := range map[string]string{"copies": ".json", "recordings": ".wav", "snapshots": ".snap"} {
		var names []string
		ents, _ := os.ReadDir(filepath.Join(s.Dir, sub))
		for _, e := range ents {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ext) {
				names = append(names, strings.TrimSuffix(e.Name(), ext))
			}
		}
		sort.Strings(names)
		out[sub] = names
	}
	return out, nil
}

func (s *Server) loadCopy(name string) (*Dump, error) {
	file, err := s.file("copies", name, ".json")
	if err != nil {
		return nil, err
	}
	d, err := LoadDump(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("there is no console copy named %q (the files tool lists them)", name)
	}
	return d, err
}

func (s *Server) diff(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		A, B, Prefix string
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	da, err := s.loadCopy(a.A)
	if err != nil {
		return nil, err
	}
	var dbb *Dump
	if a.B == "" || strings.EqualFold(a.B, "live") {
		a.B = "live"
		c, err := s.cons()
		if err != nil {
			return nil, err
		}
		if dbb, err = c.TakeDump(ctx, ""); err != nil {
			return nil, err
		}
	} else if dbb, err = s.loadCopy(a.B); err != nil {
		return nil, err
	}
	ch := DiffDumps(da, dbb, a.Prefix)
	out := map[string]any{"a": a.A, "b": a.B, "different": len(ch)}
	if len(ch) > 400 {
		out["note"] = fmt.Sprintf("Showing the first 400 of %d; use prefix to narrow it.", len(ch))
		ch = ch[:400]
	}
	out["changes"] = ch
	return out, nil
}

func (s *Server) set(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		Path   string `json:"path"`
		Value  any    `json:"value"`
		Reason string `json:"reason"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if a.Value == nil {
		return nil, errors.New("give a value")
	}
	if s.Mode == ModeReadOnly {
		r := s.change(ctx, nil, a.Path, a.Value, a.Reason)
		return nil, errors.New(r.Error)
	}
	c, err := s.cons()
	if err != nil {
		return nil, err
	}
	r := s.change(ctx, c, a.Path, a.Value, a.Reason)
	if !r.OK {
		return nil, errors.New(r.Error)
	}
	return r, nil
}

func (s *Server) apply(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		Changes   []PathValue `json:"changes"`
		Reason    string      `json:"reason"`
		KeepGoing bool        `json:"keep_going"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if len(a.Changes) == 0 || len(a.Changes) > 100 {
		return nil, errors.New("give 1 to 100 changes")
	}
	var c *Console
	if s.Mode != ModeReadOnly {
		var err error
		if c, err = s.cons(); err != nil {
			return nil, err
		}
	}
	var results []changeResult
	done, failed := 0, 0
	for _, ch := range a.Changes {
		if ch.Value == nil {
			return nil, fmt.Errorf("%s: give a value", ch.Path)
		}
		r := s.change(ctx, c, ch.Path, ch.Value, a.Reason)
		results = append(results, r)
		if r.OK {
			done++
			continue
		}
		failed++
		if !a.KeepGoing {
			break
		}
	}
	out := map[string]any{"changed": done, "failed": failed, "not_attempted": len(a.Changes) - len(results), "results": results}
	if failed > 0 {
		b, _ := json.MarshalIndent(out, "", " ")
		return nil, errors.New(string(b))
	}
	return out, nil
}

func (s *Server) mute(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		Strip  string `json:"strip"`
		Muted  *bool  `json:"muted"`
		Reason string `json:"reason"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if a.Muted == nil {
		return nil, errors.New("say muted true or false")
	}
	ref, err := parseStrip(a.Strip)
	if err != nil {
		return nil, err
	}
	v := 0.0
	if *a.Muted {
		v = 1
	}
	var c *Console
	if s.Mode != ModeReadOnly {
		if c, err = s.cons(); err != nil {
			return nil, err
		}
	}
	r := s.change(ctx, c, ref.Path()+"/mute", v, a.Reason)
	if !r.OK {
		return nil, errors.New(r.Error)
	}
	state := "unmuted"
	if r.After == "1" {
		state = "muted"
	}
	return map[string]any{"strip": a.Strip, "reads_back": state, "was": map[string]string{"0": "unmuted", "1": "muted"}[r.Before]}, nil
}

func (s *Server) changeLog(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		Count float64 `json:"count"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	n := int(a.Count)
	if n <= 0 || n > 500 {
		n = 30
	}
	return map[string]any{"entries": s.log.tail(n), "file": s.log.file}, nil
}

func (s *Server) audioDevices(ctx context.Context, _ json.RawMessage) (any, error) {
	devs, err := listAudioDevices(ctx, s.FFmpeg)
	if err != nil {
		return nil, err
	}
	return map[string]any{"devices": devs, "note": "The console's USB audio shows up here when its USB cable is plugged into this computer. Which console signal is on which USB channel is set on the console (Routing, USB outputs)."}, nil
}

func (s *Server) recording(name string) (*wav, string, error) {
	file, err := s.file("recordings", name, ".wav")
	if err != nil {
		return nil, "", err
	}
	base := strings.TrimSuffix(filepath.Base(file), ".wav")
	s.waitFor(context.Background(), base)
	w, err := readWAV(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", fmt.Errorf("there is no recording named %q (the files tool lists them)", name)
	}
	return w, strings.TrimSuffix(filepath.Base(file), ".wav"), err
}

func measureAll(w *wav, name string, only int) ([]Measurement, error) {
	if only < 0 || only > len(w.Channels) {
		return nil, fmt.Errorf("%s has %d channels", name, len(w.Channels))
	}
	var out []Measurement
	for i, ch := range w.Channels {
		if only != 0 && only != i+1 {
			continue
		}
		m := measure(ch, w.Rate)
		m.File, m.Channel = name, i+1
		out = append(out, m)
	}
	return out, nil
}

func (s *Server) record(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		Device  string   `json:"device"`
		Devices []string `json:"devices"`
		Seconds float64  `json:"seconds"`
		Name    string   `json:"name"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if a.Name == "" {
		a.Name = stamp()
	}
	if a.Device != "" && len(a.Devices) > 0 {
		return nil, errors.New("give device or devices, not both")
	}
	if len(a.Devices) == 0 {
		if a.Device == "" {
			return nil, errors.New("say which device to record (the audio_devices tool lists them)")
		}
		return s.recordOne(ctx, a.Device, a.Seconds, a.Name)
	}
	if len(a.Devices) > maxTogether {
		return nil, fmt.Errorf("at most %d devices at once", maxTogether)
	}
	// check every name first, so nothing starts unless all can
	names := make([]string, len(a.Devices))
	for i := range a.Devices {
		names[i] = a.Name + "_" + strconv.Itoa(i+1)
		if _, err := s.file("recordings", names[i], ".wav"); err != nil {
			return nil, err
		}
	}
	out := make([]map[string]any, len(a.Devices))
	var wg sync.WaitGroup
	for i, d := range a.Devices {
		wg.Add(1)
		go func(i int, d string) {
			defer wg.Done()
			r, err := s.recordOne(ctx, d, a.Seconds, names[i])
			if err != nil {
				r = map[string]any{"error": err.Error()}
			}
			r["device"] = d
			out[i] = r
		}(i, d)
	}
	wg.Wait()
	return map[string]any{"recordings": out, "note": "These were recorded at the same moment, so their levels can be compared directly."}, nil
}

const maxTogether = 4

func (s *Server) recordOne(ctx context.Context, device string, seconds float64, name string) (map[string]any, error) {
	file, err := s.file("recordings", name, ".wav")
	if err != nil {
		return nil, err
	}
	base := strings.TrimSuffix(filepath.Base(file), ".wav")
	done := s.begin(base)
	err = captureAudio(ctx, s.FFmpeg, device, seconds, file)
	done()
	if err != nil {
		return nil, err
	}
	w, base, err := s.recording(name)
	if err != nil {
		return nil, err
	}
	ms, _ := measureAll(w, base, 0)
	return map[string]any{"recording": base, "channels": len(w.Channels), "measurements": ms}, nil
}

func (s *Server) tempo(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		File    string  `json:"file"`
		Channel float64 `json:"channel"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	w, name, err := s.recording(a.File)
	if err != nil {
		return nil, err
	}
	ch := int(a.Channel)
	if ch == 0 {
		ch = 1
	}
	if ch < 1 || ch > len(w.Channels) {
		return nil, fmt.Errorf("%s has %d channels", name, len(w.Channels))
	}
	t := estimateTempo(w.Channels[ch-1], w.Rate)
	t.File, t.Channel = name, ch
	return t, nil
}

func (s *Server) meters(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		Strips  []string `json:"strips"`
		Seconds float64  `json:"seconds"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if len(a.Strips) == 0 || len(a.Strips) > maxMeterStrips {
		return nil, fmt.Errorf("give 1 to %d strips", maxMeterStrips)
	}
	if a.Seconds == 0 {
		a.Seconds = 3
	}
	if a.Seconds < 1 || a.Seconds > maxMeterSeconds {
		return nil, fmt.Errorf("watch for 1 to %d seconds", maxMeterSeconds)
	}
	var strips []stripRef
	for _, t := range a.Strips {
		r, err := parseStrip(t)
		if err != nil {
			return nil, err
		}
		if meterWords(r) == 0 {
			return nil, fmt.Errorf("%s has no meter (mute groups carry no audio)", t)
		}
		strips = append(strips, r)
	}
	addr, err := s.nativeAddr()
	if err != nil {
		return nil, err
	}
	c, _ := s.cons()
	sums, packets, err := readMeters(ctx, addr, strips, time.Duration(a.Seconds*float64(time.Second)))
	if err != nil {
		return nil, err
	}
	out := make([]MeterReading, len(strips))
	for i, r := range strips {
		m := sums[i]
		rd := MeterReading{Strip: r.Kind + ":" + strconv.Itoa(r.N),
			InPeak: round1(m.inPk), InAvg: round1(db(m.inPow / float64(max(m.n, 1)))),
			OutPeak: round1(m.outPk), OutAvg: round1(db(m.outPow / float64(max(m.n, 1))))}
		if c != nil {
			if v, err := c.Get(ctx, r.Path()+"/name"); err == nil {
				rd.Name = v.s
			}
		}
		if meterWords(r) >= 10 && m.n > 0 {
			g, d := m.gateOpen*100/m.n, m.dynBusy*100/m.n
			rd.GateOpen, rd.CompActive = &g, &d
		}
		out[i] = rd
	}
	return map[string]any{"seconds": a.Seconds, "readings_taken": packets, "strips": out,
		"note": "Levels are in dB below full scale as the console's meters show them. in = at the strip's input, out = after its fader and processing. A muted strip shows input but no output."}, nil
}

func (s *Server) measure(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		File    string  `json:"file"`
		Channel float64 `json:"channel"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	w, name, err := s.recording(a.File)
	if err != nil {
		return nil, err
	}
	return measureAll(w, name, int(a.Channel))
}

func (s *Server) compare(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		A        string  `json:"a"`
		B        string  `json:"b"`
		ChannelA float64 `json:"channel_a"`
		ChannelB float64 `json:"channel_b"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	one := func(file string, ch float64) (Measurement, error) {
		if ch == 0 {
			ch = 1
		}
		w, name, err := s.recording(file)
		if err != nil {
			return Measurement{}, err
		}
		ms, err := measureAll(w, name, int(ch))
		if err != nil {
			return Measurement{}, err
		}
		if ms[0].Silent || ms[0].Shape == nil {
			return Measurement{}, fmt.Errorf("%s channel %d has nothing to compare (silent or too short)", name, int(ch))
		}
		return ms[0], nil
	}
	ma, err := one(a.A, a.ChannelA)
	if err != nil {
		return nil, err
	}
	mb, err := one(a.B, a.ChannelB)
	if err != nil {
		return nil, err
	}
	return compare(ma, mb), nil
}

func (s *Server) buildSnapshot(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		Frame   string      `json:"frame"`
		Copy    string      `json:"copy"`
		Name    string      `json:"name"`
		Changes []PathValue `json:"changes"`
		Keep    []string    `json:"keep_from_frame"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	frameFile, err := s.file("snapshots", a.Frame, ".snap")
	if err != nil {
		return nil, err
	}
	outFile, err := s.file("snapshots", a.Name, ".snap")
	if err != nil {
		return nil, err
	}
	if frameFile == outFile {
		return nil, errors.New("give the new snapshot a different name from the frame")
	}
	if _, err := os.Stat(outFile); err == nil {
		return nil, fmt.Errorf("a snapshot named %q already exists; pick another name", a.Name)
	}
	frame, err := os.ReadFile(frameFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("there is no frame snapshot named %q in %s. Save any snapshot from this console (WING Edit: Library, Save; or on the console to a USB stick) and put the .snap file there", a.Frame, filepath.Join(s.Dir, "snapshots"))
	}
	if err != nil {
		return nil, err
	}
	d, err := s.loadCopy(a.Copy)
	if err != nil {
		return nil, err
	}
	rep, err := BuildSnapshot(frame, d, a.Changes, a.Keep)
	if err != nil {
		return nil, err
	}
	if !rep.Verified {
		b, _ := json.MarshalIndent(rep, "", " ")
		return nil, errors.New("the snapshot did not pass its own check and was not written:\n" + string(b))
	}
	if err := os.WriteFile(outFile, rep.bytes, 0o644); err != nil {
		return nil, err
	}
	rep.File = outFile
	return rep, nil
}

// recall loads one scene of the open show: choose it, send GO, then read
// back which scene the console says is active.
func (s *Server) recall(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		Scene  int    `json:"scene"`
		Reason string `json:"reason"`
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if a.Scene < 1 {
		return nil, errors.New("scene: give the scene's number in the open show, starting at 1")
	}
	c, err := s.cons()
	if err != nil {
		return nil, err
	}
	const lib = "/$ctl/lib/"
	if r := s.change(ctx, c, lib+"$actionidx", a.Scene, a.Reason); !r.OK {
		return nil, errors.New(r.Error)
	}
	if r := s.change(ctx, c, lib+"$action", "GO", a.Reason); !r.OK {
		return nil, errors.New(r.Error)
	}
	select {
	case <-time.After(400 * time.Millisecond):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	cur, err := c.Get(ctx, lib+"$actidx")
	if err != nil {
		return nil, fmt.Errorf("the recall was sent, but the active scene could not be read back: %w", err)
	}
	if int(cur.f) != a.Scene {
		return nil, fmt.Errorf("asked for scene %d, the console shows scene %d (is a show open with that many scenes?)", a.Scene, int(cur.f))
	}
	out := map[string]any{"scene": a.Scene, "recalled": true}
	if n, err := c.Get(ctx, lib+"$active"); err == nil {
		out["name"] = n.s
	}
	return out, nil
}
