package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dbToPos: the fake console only needs a plausible fader position.
func dbToPos(db float64) float64 {
	if db <= -144 {
		return 0
	}
	return math.Min(1, math.Max(0, (db+90)/100))
}

func faderStrips() []stripRef {
	var out []stripRef
	for _, s := range allStrips() {
		if s.Kind != "mgrp" {
			out = append(out, s)
		}
	}
	return out
}

func newTestServer(t *testing.T, mode Mode) (*Server, *fakeWing) {
	t.Helper()
	f := newFakeWing(t)
	s, err := NewServer(t.TempDir(), mode, fmt.Sprintf("127.0.0.1:%d", f.oscPort()), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if s.console != nil {
			s.console.Close()
		}
	})
	return s, f
}

// call runs one tool the way an agent would and returns its text and error flag.
func call(t *testing.T, s *Server, name string, args any) (string, bool) {
	t.Helper()
	b, _ := json.Marshal(args)
	for _, tl := range s.tools() {
		if tl.Name == name {
			tl := tl
			res := callResult(&tl, context.Background(), b)
			return res["content"].([]map[string]any)[0]["text"].(string), res["isError"].(bool)
		}
	}
	t.Fatalf("no tool %s", name)
	return "", true
}

func mustCall(t *testing.T, s *Server, name string, args any) string {
	t.Helper()
	out, isErr := call(t, s, name, args)
	if isErr {
		t.Fatalf("%s failed: %s", name, out)
	}
	return out
}

func mustFail(t *testing.T, s *Server, name string, args any, want string) string {
	t.Helper()
	out, isErr := call(t, s, name, args)
	if !isErr {
		t.Fatalf("%s should have been refused, got: %s", name, out)
	}
	if !strings.Contains(out, want) {
		t.Fatalf("%s: refusal should mention %q, got: %s", name, want, out)
	}
	return out
}

type M = map[string]any

func TestProtocol(t *testing.T) {
	s, _ := newTestServer(t, ModeReadOnly)
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"status","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"nope"}`,
		`not json`,
	}, "\n") + "\n"
	var out bytes.Buffer
	if err := s.serve(context.Background(), strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]any{}
	for _, ln := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(ln), &m); err != nil {
			t.Fatalf("bad line %q", ln)
		}
		got[fmt.Sprint(m["id"])] = m
	}
	if len(got) != 5 {
		t.Fatalf("want 5 replies (no reply to the notification), got %d: %s", len(got), out.String())
	}
	init := got["1"]["result"].(map[string]any)
	if init["protocolVersion"] != "2025-06-18" || !strings.Contains(init["instructions"].(string), "readonly") {
		t.Fatalf("initialize: %v", init)
	}
	tools := got["2"]["result"].(map[string]any)["tools"].([]any)
	if len(tools) < 15 {
		t.Fatalf("only %d tools", len(tools))
	}
	for _, x := range tools {
		tl := x.(map[string]any)
		if tl["description"] == "" || tl["inputSchema"].(map[string]any)["type"] != "object" {
			t.Fatalf("tool %v lacks a description or schema", tl["name"])
		}
	}
	st := got["3"]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(st, "Test WING") || !strings.Contains(st, `"mode": "readonly"`) {
		t.Fatalf("status: %s", st)
	}
	if got["4"]["error"] == nil || got["<nil>"]["error"] == nil {
		t.Fatalf("unknown method and bad JSON should be errors: %s", out.String())
	}
}

func TestReadOnlyRefusesAndLogs(t *testing.T) {
	s, f := newTestServer(t, ModeReadOnly)
	mustFail(t, s, "set", M{"path": "/ch/1/fdr", "value": -5, "reason": "test"}, "read-only")
	mustFail(t, s, "mute", M{"strip": "ch:1", "muted": true, "reason": "test"}, "read-only")
	mustFail(t, s, "apply", M{"changes": []M{{"path": "/ch/1/fdr", "value": -5}}, "reason": "test"}, "read-only")
	if n := f.setsCount(); n != 0 {
		t.Fatalf("read-only mode sent %d writes to the console", n)
	}
	if log := mustCall(t, s, "change_log", M{}); strings.Count(log, `"ok": false`) != 3 {
		t.Fatalf("refusals should be logged: %s", log)
	}
	// reading still works
	if out := mustCall(t, s, "get", M{"paths": []string{"/ch/1/name", "/ch/1/fdr", "/nope/1"}}); !strings.Contains(out, "Pulpit") || !strings.Contains(out, "-oo") || !strings.Contains(out, "error") {
		t.Fatalf("get: %s", out)
	}
}

func TestFullModeChanges(t *testing.T) {
	s, f := newTestServer(t, ModeFull)
	mustCall(t, s, "set", M{"path": "/ch/1/fdr", "value": -20, "reason": "t"})
	out := mustCall(t, s, "set", M{"path": "/ch/1/fdr", "value": -14, "reason": "t"})
	if !strings.Contains(out, `"before": "-20.0"`) || !strings.Contains(out, `"after": "-14.0"`) {
		t.Fatalf("set should report before and after: %s", out)
	}
	if got := f.get("/ch/1/fdr").f; got != -14 {
		t.Fatalf("console fader is %v", got)
	}
	// down is free, and "-oo" works
	mustCall(t, s, "set", M{"path": "/ch/1/fdr", "value": "-oo", "reason": "t"})
	if got := f.get("/ch/1/fdr").f; got != -144 {
		t.Fatalf("console fader is %v", got)
	}
	// EQ-type settings are allowed, choices by name, whole numbers checked
	mustCall(t, s, "set", M{"path": "/ch/1/flt/lcf", "value": 110, "reason": "t"})
	mustCall(t, s, "set", M{"path": "/ch/1/flt/lcs", "value": "12", "reason": "t"})
	mustFail(t, s, "set", M{"path": "/ch/1/flt/lc", "value": 0.5, "reason": "t"}, "whole numbers")
	mustFail(t, s, "set", M{"path": "/ch/1/flt/lcf", "value": 99999, "reason": "t"}, "refused")
	// mute with read-back
	if out := mustCall(t, s, "mute", M{"strip": "CH 3", "muted": true, "reason": "t"}); !strings.Contains(out, `"reads_back": "muted"`) {
		t.Fatalf("mute: %s", out)
	}
	if f.get("/ch/3/mute").i != 1 {
		t.Fatal("ch 3 not muted on the console")
	}
	// a console that silently ignores changes is reported, not assumed
	f.mu.Lock()
	f.dropSets = true
	f.mu.Unlock()
	mustFail(t, s, "mute", M{"strip": "ch:3", "muted": false, "reason": "t"}, "the console reads 1")
	f.mu.Lock()
	f.dropSets = false
	f.mu.Unlock()
	// apply stops at the first failure
	out, isErr := call(t, s, "apply", M{"reason": "t", "changes": []M{
		{"path": "/ch/2/flt/lcf", "value": 120}, {"path": "/ch/2/flt/lc", "value": 0.5}, {"path": "/ch/2/flt/hcf", "value": 9000}}})
	if !isErr || !strings.Contains(out, `"changed": 1`) || !strings.Contains(out, `"not_attempted": 1`) {
		t.Fatalf("apply: %s", out)
	}
	if f.get("/ch/2/flt/hcf").f != 10000 {
		t.Fatal("apply carried on after a failure")
	}
}

func TestFullModeAllowsPatchingAndLiveControls(t *testing.T) {
	s, f := newTestServer(t, ModeFull)
	mustCall(t, s, "set", M{"path": "/ch/1/in/conn/grp", "value": "A", "reason": "t"})
	mustCall(t, s, "set", M{"path": "/ch/1/fdr", "value": 5, "reason": "t"})
	if f.get("/ch/1/in/conn/grp").i != 3 {
		t.Fatal("patch not changed")
	}
	out := mustCall(t, s, "recall", M{"scene": 2, "reason": "t"})
	if !strings.Contains(out, `"recalled": true`) || f.get("/$ctl/lib/$actidx").i != 2 {
		t.Fatalf("recall: %s", out)
	}
	// a scene the show does not have is reported, not assumed
	mustFail(t, s, "recall", M{"scene": 999, "reason": "t"}, "the console shows scene")
	// a plain trigger goes through set and says it cannot be read back
	if out := mustCall(t, s, "set", M{"path": "/rec/$action", "value": "REC", "reason": "t"}); !strings.Contains(out, "trigger") {
		t.Fatalf("trigger note missing: %s", out)
	}
	log := mustCall(t, s, "change_log", M{})
	if !strings.Contains(log, "$actionidx") {
		t.Fatalf("recall should be in the change log: %s", log)
	}
}

func TestCopyDiffFindListStrips(t *testing.T) {
	s, _ := newTestServer(t, ModeFull)
	out := mustCall(t, s, "copy_console", M{"name": "before", "note": "start"})
	if !strings.Contains(out, `"copy": "before"`) {
		t.Fatal(out)
	}
	mustCall(t, s, "set", M{"path": "/ch/4/fdr", "value": -3, "reason": "t"})
	mustCall(t, s, "set", M{"path": "/ch/4/name", "value": "Pastor", "reason": "t"})
	d := mustCall(t, s, "diff", M{"a": "before"})
	if !strings.Contains(d, `"different": 2`) || !strings.Contains(d, "/ch/4/fdr") || strings.Contains(d, "/$") {
		t.Fatalf("diff: %s", d)
	}
	mustCall(t, s, "copy_console", M{"name": "after"})
	if d := mustCall(t, s, "diff", M{"a": "before", "b": "after", "prefix": "/ch/4/name"}); !strings.Contains(d, `"different": 1`) {
		t.Fatalf("diff with prefix: %s", d)
	}
	if out := mustCall(t, s, "find", M{"query": "pastor"}); !strings.Contains(out, `"strip": "ch:4"`) {
		t.Fatalf("find by name: %s", out)
	}
	if out := mustCall(t, s, "find", M{"query": "ch/7 flt lcf"}); !strings.Contains(out, `"/ch/7/flt/lcf"`) || !strings.Contains(out, `"settings_matched": 1`) {
		t.Fatalf("find by path: %s", out)
	}
	if out := mustCall(t, s, "list", M{"path": "/ch/1/flt"}); !strings.Contains(out, `"/ch/1/flt/lcs"`) || !strings.Contains(out, `"24"`) {
		t.Fatalf("list: %s", out)
	}
	if out := mustCall(t, s, "strips", M{}); !strings.Contains(out, "Pulpit") || !strings.Contains(out, "Pastor") || strings.Contains(out, `"ch:2"`) {
		t.Fatalf("strips: %s", out)
	}
	if out := mustCall(t, s, "files", M{}); !strings.Contains(out, "before") || !strings.Contains(out, "after") {
		t.Fatalf("files: %s", out)
	}
	mustFail(t, s, "copy_console", M{"name": "../escape"}, "not a usable file name")
}

func TestBuildSnapshot(t *testing.T) {
	s, _ := newTestServer(t, ModeFull)
	frame := `{"type":"snapshot.10","creator":"WING Edit","ae_data":{"ch":{"1":{"name":"old","mute":true,"fdr":-144,"zz":1,"flt":{"lcf":100.0000001,"lcs":"24","lc":false},"in":{"conn":{"grp":"LCL","in":1}}}},"fx":{"1":{"mdl":"ST-DL","fxmix":50}},"io":{"x":{"y":7}}},"ce_data":{"layer":[1,2,{"a":null}]}}`
	os.WriteFile(filepath.Join(s.Dir, "snapshots", "frame.snap"), []byte(frame), 0o644)
	mustCall(t, s, "set", M{"path": "/ch/1/fdr", "value": -6.5, "reason": "t"})
	mustCall(t, s, "set", M{"path": "/ch/1/flt/lc", "value": 1, "reason": "t"})
	mustCall(t, s, "set", M{"path": "/ch/1/flt/lcs", "value": "12", "reason": "t"})
	mustCall(t, s, "set", M{"path": "/fx/1/fxmix", "value": 80, "reason": "t"})
	mustCall(t, s, "copy_console", M{"name": "now"})
	out := mustCall(t, s, "build_snapshot", M{"frame": "frame", "copy": "now", "name": "built",
		"changes": []M{{"path": "/ch/1/mute", "value": false}, {"path": "/ch/1/in/conn/in", "value": 3}}})
	if !strings.Contains(out, `"verified": true`) || !strings.Contains(out, "/fx/1/") {
		t.Fatalf("report: %s", out)
	}
	b, err := os.ReadFile(filepath.Join(s.Dir, "snapshots", "built.snap"))
	if err != nil {
		t.Fatal(err)
	}
	// name and input source group from the console; fader, filter from the console; lcf kept exactly (same value); zz and io
	// are not on the console and stay; fx 1 has another model on the console (HALL) so its block stays;
	// key order and everything outside ae_data untouched.
	want := `{"type":"snapshot.10","creator":"WING Edit","ae_data":{"ch":{"1":{"name":"Pulpit","mute":false,"fdr":-6.5,"zz":1,"flt":{"lcf":100.0000001,"lcs":"12","lc":true},"in":{"conn":{"grp":"A","in":3}}}},"fx":{"1":{"mdl":"ST-DL","fxmix":50}},"io":{"x":{"y":7}}},"ce_data":{"layer":[1,2,{"a":null}]}}`
	if string(b) != want {
		t.Fatalf("snapshot:\n got %s\nwant %s", b, want)
	}
	mustFail(t, s, "build_snapshot", M{"frame": "frame", "copy": "now", "name": "built"}, "already exists")
	mustFail(t, s, "build_snapshot", M{"frame": "frame", "copy": "now", "name": "b2", "changes": []M{{"path": "/ch/1/nope", "value": 1}}}, "no such setting")
	mustFail(t, s, "build_snapshot", M{"frame": "missing", "copy": "now", "name": "b3"}, "Save any snapshot")
}

func writeWAV(t *testing.T, file string, rate int, chans ...[]float64) {
	t.Helper()
	n := len(chans[0])
	data := make([]byte, n*len(chans)*2)
	for i := 0; i < n; i++ {
		for c, ch := range chans {
			binary.LittleEndian.PutUint16(data[(i*len(chans)+c)*2:], uint16(int16(math.Round(ch[i]*32767))))
		}
	}
	h := make([]byte, 44)
	copy(h, "RIFF")
	binary.LittleEndian.PutUint32(h[4:], uint32(36+len(data)))
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:], 16)
	binary.LittleEndian.PutUint16(h[20:], 1)
	binary.LittleEndian.PutUint16(h[22:], uint16(len(chans)))
	binary.LittleEndian.PutUint32(h[24:], uint32(rate))
	binary.LittleEndian.PutUint32(h[28:], uint32(rate*len(chans)*2))
	binary.LittleEndian.PutUint16(h[32:], uint16(len(chans)*2))
	binary.LittleEndian.PutUint16(h[34:], 16)
	copy(h[36:], "data")
	binary.LittleEndian.PutUint32(h[40:], uint32(len(data)))
	if err := os.WriteFile(file, append(h, data...), 0o644); err != nil {
		t.Fatal(err)
	}
}

func tone(rate int, seconds float64, amp float64, hz ...float64) []float64 {
	x := make([]float64, int(float64(rate)*seconds))
	for i := range x {
		for _, f := range hz {
			x[i] += amp * math.Sin(2*math.Pi*f*float64(i)/float64(rate))
		}
	}
	return x
}

func TestMeasureAndCompare(t *testing.T) {
	s, _ := newTestServer(t, ModeReadOnly)
	rec := filepath.Join(s.Dir, "recordings")
	// 1 kHz at -20 dBFS peak (-23 dBFS RMS): by definition about -23 LUFS
	writeWAV(t, filepath.Join(rec, "tone.wav"), 48000, tone(48000, 5, 0.1, 1000), make([]float64, 48000*5))
	var ms []Measurement
	if err := json.Unmarshal([]byte(mustCall(t, s, "measure", M{"file": "tone"})), &ms); err != nil || len(ms) != 2 {
		t.Fatalf("measure: %v %v", err, ms)
	}
	m := ms[0]
	if math.Abs(m.PeakDB+20) > 0.2 || math.Abs(m.RMSDB+23) > 0.2 || m.LUFS == nil || math.Abs(*m.LUFS+23) > 0.4 || m.Clipping {
		t.Fatalf("1 kHz tone measured wrong: %+v lufs %v", m, m.LUFS)
	}
	if m.Shape["mid_500_1500"] < -0.5 || m.Shape["air_4000_10000"] > -40 {
		t.Fatalf("tone shape wrong: %v", m.Shape)
	}
	if !ms[1].Silent {
		t.Fatal("the empty channel should read as silent")
	}
	// also at 44.1 kHz, so the loudness filter is right at any rate
	writeWAV(t, filepath.Join(rec, "tone44.wav"), 44100, tone(44100, 5, 0.1, 1000))
	json.Unmarshal([]byte(mustCall(t, s, "measure", M{"file": "tone44", "channel": 1})), &ms)
	if ms[0].LUFS == nil || math.Abs(*ms[0].LUFS+23) > 0.4 {
		t.Fatalf("44.1 kHz loudness: %v", ms[0].LUFS)
	}
	// a full voice against a thin one: same mids, B has less body and more presence
	writeWAV(t, filepath.Join(rec, "full.wav"), 48000, tone(48000, 4, 0.05, 300, 1000, 3000))
	thin := tone(48000, 4, 0.05, 1000)
	for i, v := range tone(48000, 4, 0.0125, 300) {
		thin[i] += v
	}
	for i, v := range tone(48000, 4, 0.1, 3000) {
		thin[i] += v
	}
	writeWAV(t, filepath.Join(rec, "thin.wav"), 48000, thin)
	out := mustCall(t, s, "compare", M{"a": "full", "b": "thin"})
	if !strings.Contains(out, "less body") || !strings.Contains(out, "more presence") {
		t.Fatalf("compare: %s", out)
	}
	var c Comparison
	json.Unmarshal([]byte(out), &c)
	for _, b := range c.Bands {
		if b.Hz == 315 && math.Abs(b.DB+12) > 1 || b.Hz == 3150 && math.Abs(b.DB-6) > 1 {
			t.Fatalf("band %d is off: %v", b.Hz, b.DB)
		}
	}
	// clipping is called out
	writeWAV(t, filepath.Join(rec, "clip.wav"), 48000, tone(48000, 2, 1.0, 100))
	if out := mustCall(t, s, "measure", M{"file": "clip"}); !strings.Contains(out, `"clipping": true`) {
		t.Fatalf("clipping not flagged: %s", out)
	}
	mustFail(t, s, "measure", M{"file": "nope"}, "no recording named")
	mustFail(t, s, "compare", M{"a": "tone", "b": "tone", "channel_b": 2}, "nothing to compare")
}

func TestRuleTable(t *testing.T) {
	for _, p := range []string{"/ch/1/fdr", "/io/in/A/1/vph", "/ch/1/dyn/mdl", "/$ctl/lib/$action"} {
		if err := checkChange(ModeFull, p); err != nil {
			t.Errorf("full mode refused %s: %v", p, err)
		}
		if err := checkChange(ModeReadOnly, p); err == nil {
			t.Errorf("read-only mode allowed %s", p)
		}
	}
}
