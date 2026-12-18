package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUSBInputs(t *testing.T) {
	win := usbInputs([]audioDevice{{Name: "Microphone (Webcam)"}, {Name: "IN 1-2 (BEHRINGER WING-USB)"}, {Name: "IN 3-4 (BEHRINGER WING-USB)"}, {Name: "OUT 1-2 (BEHRINGER WING-USB)"}})
	if len(win) != 4 || win[3] != (usbIn{"IN 3-4 (BEHRINGER WING-USB)", 0}) || win[4] != (usbIn{"IN 3-4 (BEHRINGER WING-USB)", 1}) {
		t.Errorf("windows pairs: %v", win)
	}
	mac := usbInputs([]audioDevice{{Name: "MacBook Pro Microphone"}, {Name: "WING"}})
	if len(mac) != maxUSB || mac[7] != (usbIn{"WING", 6}) {
		t.Errorf("one device with every channel: %d %v", len(mac), mac[7])
	}
	lin := usbInputs([]audioDevice{{Name: "default"}, {Name: "plughw:CARD=WING,DEV=0", Kind: "WING"}})
	if lin[1].Device != "plughw:CARD=WING,DEV=0" {
		t.Errorf("linux: %v", lin[1])
	}
	if got := usbInputs([]audioDevice{{Name: "Built-in Microphone"}}); len(got) != 0 {
		t.Errorf("no console: %v", got)
	}
}

func TestWavHeader(t *testing.T) {
	var b bytes.Buffer
	b.WriteString("RIFF\xff\xff\xff\xffWAVE")
	b.WriteString("LIST")
	binary.Write(&b, binary.LittleEndian, uint32(5))
	b.WriteString("hello\x00") // odd size, padded
	b.WriteString("fmt ")
	binary.Write(&b, binary.LittleEndian, uint32(40)) // the long form ffmpeg writes for many channels
	fmtChunk := make([]byte, 40)
	binary.LittleEndian.PutUint16(fmtChunk[0:], 0xFFFE)
	binary.LittleEndian.PutUint16(fmtChunk[2:], 48)
	binary.LittleEndian.PutUint32(fmtChunk[4:], 44100)
	binary.LittleEndian.PutUint16(fmtChunk[14:], 16)
	b.Write(fmtChunk)
	b.WriteString("data\xff\xff\xff\xffXY")
	rate, ch, bits, err := wavHeader(&b)
	if err != nil || rate != 44100 || ch != 48 || bits != 16 {
		t.Fatalf("header: %d %d %d %v", rate, ch, bits, err)
	}
	if rest, _ := io.ReadAll(&b); string(rest) != "XY" {
		t.Errorf("sound should start right after the header, got %q", rest)
	}
	if _, _, _, err := wavHeader(strings.NewReader("not a wav file at all, sorry")); err == nil {
		t.Error("junk was accepted as WAV")
	}
}

func newTestAnalyzer(t *testing.T, mode Mode) (*analyzer, *fakeWing) {
	t.Helper()
	s, f := newTestServer(t, mode)
	a := newAnalyzer(s, true)
	a.findAudio(context.Background())
	if err := a.readStrips(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := a.readRoutes(context.Background()); err != nil {
		t.Fatal(err)
	}
	return a, f
}

func fakeRoute(f *fakeWing, usb int) string {
	g := f.get(usbPath(usb, "grp"))
	return fmt.Sprintf("%s %d", g.items[g.i], f.get(usbPath(usb, "in")).i)
}

func slotOf(st stateView, id string) slotView {
	for _, sl := range st.Slots {
		if sl.ID == id {
			return sl
		}
	}
	return slotView{}
}

func TestAnalyzerState(t *testing.T) {
	a, _ := newTestAnalyzer(t, ModeReadOnly)
	st := a.state()
	if len(st.Slots) != 8 || st.CanPatch || st.Console == "" {
		t.Fatalf("first look: %d slots, canPatch %v, console %q", len(st.Slots), st.CanPatch, st.Console)
	}
	if sl := slotOf(st, "usb:1"); sl.Name != "Matrix 2 L" || !sl.Mix || sl.Source != "mtx:2:L" || sl.Open || !sl.Audio {
		t.Errorf("USB 1 carries the second matrix's left side: %+v", sl)
	}
	if sl := slotOf(st, "usb:3"); sl.Name != "Channel 3" || sl.Mix || sl.Source != "ch:3" || !strings.Contains(sl.Sub, "A 3") {
		t.Errorf("USB 3 carries channel 3's input: %+v", sl)
	}
	names := map[string]string{}
	for _, s := range st.Sources {
		names[s.ID] = s.Name
	}
	if names["ch:1"] != "Pulpit" || names["bus:2:R"] != "Bus 2 R" || names["main:1:L"] != "Main 1 L" || names["mtx:8:R"] != "Matrix 8 R" {
		t.Errorf("sources: %v %v %v %v", names["ch:1"], names["bus:2:R"], names["main:1:L"], names["mtx:8:R"])
	}
	if len(st.Sources) != 40+2*(16+4+8) {
		t.Errorf("%d sources", len(st.Sources))
	}
}

func TestAnalyzerPatch(t *testing.T) {
	ctx := context.Background()
	ro, f := newTestAnalyzer(t, ModeReadOnly)
	ro.cfg.Open = []int{5}
	if err := ro.patch(ctx, 5, "ch:1"); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Errorf("read-only mode must refuse: %v", err)
	}
	if got := fakeRoute(f, 5); got != "A 5" {
		t.Errorf("read-only changed the console: %s", got)
	}

	a, f := newTestAnalyzer(t, ModeFull)
	if err := a.patch(ctx, 5, "ch:1"); err == nil || !strings.Contains(err.Error(), "locked") {
		t.Errorf("a locked channel must refuse: %v", err)
	}
	if err := a.patch(ctx, 1, "ch:1"); err == nil {
		t.Error("USB 1 is locked (it may feed the stream) and must refuse")
	}
	if fakeRoute(f, 5) != "A 5" || fakeRoute(f, 1) != "MTX 3" {
		t.Errorf("a refused change reached the console: %s, %s", fakeRoute(f, 5), fakeRoute(f, 1))
	}
	a.cfg.Open = []int{5, 6}
	if err := a.patch(ctx, 20, "ch:1"); err == nil {
		t.Error("a channel the page does not show must refuse")
	}
	for _, bad := range []string{"", "ch:0", "ch:41", "bus:1", "bus:1:X", "dca:1:L", "ch:1:L", "nope"} {
		if err := a.patch(ctx, 5, bad); err == nil {
			t.Errorf("source %q was accepted", bad)
		}
	}
	if err := a.patch(ctx, 5, "ch:1"); err != nil {
		t.Fatal(err)
	}
	if got := fakeRoute(f, 5); got != "A 1" {
		t.Errorf("USB 5 should carry channel 1's input, has %s", got)
	}
	if err := a.patch(ctx, 5, "mtx:1:R"); err != nil {
		t.Fatal(err)
	}
	if err := a.patch(ctx, 6, "bus:12:L"); err != nil {
		t.Fatal(err)
	}
	if fakeRoute(f, 5) != "MTX 2" || fakeRoute(f, 6) != "BUS 23" {
		t.Errorf("mix sources: %s, %s", fakeRoute(f, 5), fakeRoute(f, 6))
	}
	st := a.state()
	if sl := slotOf(st, "usb:5"); !st.Changed || sl.Name != "Matrix 1 R" || !sl.Mix {
		t.Errorf("after patching: changed %v, %+v", st.Changed, sl)
	}
	if log := a.s.log.tail(20); len(log) < 6 || !strings.Contains(log[len(log)-1].Reason, "analyzer") {
		t.Errorf("every change belongs in the change log: %d entries", len(log))
	}
	if err := a.restore(ctx); err != nil {
		t.Fatal(err)
	}
	if fakeRoute(f, 5) != "A 5" || fakeRoute(f, 6) != "A 6" || a.state().Changed {
		t.Errorf("put back: %s, %s, changed %v", fakeRoute(f, 5), fakeRoute(f, 6), a.state().Changed)
	}
}

func TestAnalyzerWeb(t *testing.T) {
	a, f := newTestAnalyzer(t, ModeFull)
	srv := httptest.NewServer(a.handler())
	defer srv.Close()
	do := func(method, path, body string, hdr map[string]string) (int, string, http.Header) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		for k, v := range hdr {
			if k == "Host" {
				req.Host = v
			} else {
				req.Header.Set(k, v)
			}
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(res.Body, 200000))
		return res.StatusCode, string(b), res.Header
	}
	page := map[string]string{"X-Jamix": "1", "Content-Type": "application/json"}
	if code, body, _ := do("GET", "/", "", nil); code != 200 || !strings.Contains(body, "jamix analyzer") {
		t.Errorf("page: %d", code)
	}
	for _, file := range []string{"/lufs.js", "/feed.js"} {
		if code, _, _ := do("GET", file, "", nil); code != 200 {
			t.Errorf("%s: %d", file, code)
		}
	}
	if code, _, _ := do("GET", "/api/state", "", map[string]string{"Host": "evil.example"}); code != 403 {
		t.Errorf("another site's name for this computer must be refused, got %d", code)
	}
	if code, _, _ := do("POST", "/api/patch", `{"usb":5,"source":"ch:1"}`, map[string]string{"X-Jamix": "1", "Origin": "http://evil.example"}); code != 403 {
		t.Errorf("another website must be refused, got %d", code)
	}
	if code, _, _ := do("POST", "/api/patch", `{"usb":5,"source":"ch:1"}`, nil); code == 200 {
		t.Error("a plain form post must be refused")
	}
	if code, body, _ := do("POST", "/api/patch", `{"usb":5,"source":"ch:1"}`, page); code != 403 || !strings.Contains(body, "locked") {
		t.Errorf("locked: %d %s", code, body)
	}
	code, body, _ := do("POST", "/api/config", `{"watch":[5,5,3,99,0],"open":[5],"extra":["-bad","Line In"],"roles":{"usb:5":"stream","usb:3":"loud"}}`, page)
	var st stateView
	if json.Unmarshal([]byte(body), &st); code != 200 || fmt.Sprint(st.Config.Watch) != "[3 5]" || fmt.Sprint(st.Config.Extra) != "[Line In]" || len(st.Config.Roles) != 1 || slotOf(st, "usb:5").Role != "stream" || !slotOf(st, "usb:5").Open {
		t.Errorf("config: %d %+v", code, st.Config)
	}
	if b, err := os.ReadFile(filepath.Join(a.s.Dir, "analyzer.json")); err != nil || !strings.Contains(string(b), `"stream"`) {
		t.Errorf("the choices should be saved: %v", err)
	}
	if again := newAnalyzer(a.s, true); fmt.Sprint(again.cfg.Watch) != "[3 5]" {
		t.Errorf("saved choices should come back: %v", again.cfg.Watch)
	}
	if code, body, _ := do("POST", "/api/patch", `{"usb":5,"source":"ch:1"}`, page); code != 200 || fakeRoute(f, 5) != "A 1" {
		t.Errorf("patch: %d %s, console has %s", code, body, fakeRoute(f, 5))
	}
	if code, _, _ := do("POST", "/api/restore", `{}`, page); code != 200 || fakeRoute(f, 5) != "A 5" {
		t.Errorf("restore: %d, console has %s", code, fakeRoute(f, 5))
	}
	if code, _, _ := do("GET", "/api/audio?device=nope&ch=0", "", nil); code != 400 {
		t.Errorf("unknown device: %d", code)
	}
	if code, _, _ := do("GET", "/api/audio?device="+strings.ReplaceAll(demoDevice, " ", "%20")+"&ch=0,x", "", nil); code != 400 {
		t.Errorf("bad channels: %d", code)
	}
	// the test tones arrive as sound
	res, err := http.Get(srv.URL + "/api/audio?device=" + strings.ReplaceAll(demoDevice, " ", "%20") + "&ch=5,0")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	buf := make([]byte, 4*960)
	if _, err := io.ReadFull(res.Body, buf); err != nil || res.Header.Get("X-Rate") != "48000" || res.Header.Get("X-Channels") != "2" {
		t.Fatalf("audio: %v %v", err, res.Header)
	}
	loud := 0
	for i := 0; i < len(buf); i += 2 {
		if v := int16(binary.LittleEndian.Uint16(buf[i:])); v > 200 || v < -200 {
			loud++
		}
	}
	if loud < 100 {
		t.Errorf("the test tones are silent (%d samples above the floor)", loud)
	}
}

// TestLiveAudio runs the real listening path: ffmpeg's output is read as it
// arrives and only the asked-for channels are passed on, in the asked order.
func TestLiveAudio(t *testing.T) {
	ff := os.Getenv("JAMIX_FFMPEG")
	if ff == "" {
		ff = "ffmpeg"
	}
	if _, err := exec.LookPath(ff); err != nil {
		t.Skip("no ffmpeg here")
	}
	a, _ := newTestAnalyzer(t, ModeReadOnly)
	a.demo = false
	a.s.FFmpeg = ff
	a.devs = []audioDevice{{Name: "pretend"}}
	a.s.liveArgs = func(string) []string {
		// left: a tone, right: silence
		return []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-re", "-f", "lavfi", "-i", "sine=frequency=1000:sample_rate=44100,pan=stereo|c0=c0|c1=0*c0",
			"-c:a", "pcm_s16le", "-flush_packets", "1", "-f", "wav", "-"}
	}
	srv := httptest.NewServer(a.handler())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/audio?device=pretend&ch=1,0", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("X-Rate") != "44100" {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("%d %v %s", res.StatusCode, res.Header, b)
	}
	buf := make([]byte, 4*4410)
	if _, err := io.ReadFull(res.Body, buf); err != nil {
		t.Fatal(err)
	}
	var first, second int
	for i := 0; i < len(buf); i += 4 {
		if int16(binary.LittleEndian.Uint16(buf[i:])) != 0 {
			first++
		}
		if int16(binary.LittleEndian.Uint16(buf[i+2:])) != 0 {
			second++
		}
	}
	if first != 0 || second < 4000 {
		t.Errorf("asked for right then left: the silent side has %d sounding samples, the tone has %d", first, second)
	}
	if code := func() int {
		r, err := http.Get(srv.URL + "/api/audio?device=pretend&ch=2")
		if err != nil {
			return 0
		}
		r.Body.Close()
		return r.StatusCode
	}(); code != 400 {
		t.Errorf("a channel the device does not have: %d", code)
	}
}

// TestAnalyzerHold keeps an analyzer with a pretend console running so the
// page can be tried by hand: JAMIX_HOLD=8792 go test -run TestAnalyzerHold -timeout 30m
func TestAnalyzerHold(t *testing.T) {
	port := os.Getenv("JAMIX_HOLD")
	if port == "" {
		t.Skip("set JAMIX_HOLD to a port to try the page by hand")
	}
	a, _ := newTestAnalyzer(t, ModeFull)
	c, _ := a.s.cons()
	for i, name := range []string{"Lead vocal", "Backing vocal", "Acoustic", "Keys", "Bass", "Kick"} {
		a.s.change(context.Background(), c, fmt.Sprintf("/ch/%d/name", i+1), name, "hold test")
	}
	a.s.change(context.Background(), c, "/mtx/2/name", "Stream", "hold test")
	a.s.change(context.Background(), c, "/mtx/1/name", "Room", "hold test")
	a.readStrips(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.watchConsole(ctx)
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		t.Fatal(err)
	}
	http.Serve(ln, a.handler())
}
