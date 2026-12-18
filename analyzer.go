package main

// The live analyzer: "jamix analyzer" serves a page on this computer that
// shows what the console is sending over its USB cable (spectrum, who fills
// which part of the range, stream loudness, room level) and lets the
// operator choose which console signal each USB channel carries.
//
// It listens on 127.0.0.1 only: the page carries live sound from the room
// and can change console routing, so it is not offered to the network.

import (
	"bufio"
	"context"
	"embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed analyzer
var analyzerFiles embed.FS

const (
	maxUSB     = 48
	demoDevice = "jamix test tones"
)

// analyzerConfig is what the operator chose on the page. It lives in
// analyzer.json in jamix's folder.
type analyzerConfig struct {
	Watch []int             `json:"watch"` // USB channels the page shows
	Open  []int             `json:"open"`  // USB channels the page may re-patch (the rest are locked)
	Extra []string          `json:"extra"` // other audio inputs of this computer to show (their first two channels)
	Roles map[string]string `json:"roles"` // slot id -> "stream" or "room"
}

func (c *analyzerConfig) clean() {
	uniq := func(in []int) []int {
		seen := map[int]bool{}
		out := []int{}
		for _, n := range in {
			if n >= 1 && n <= maxUSB && !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
		sort.Ints(out)
		return out
	}
	c.Watch, c.Open = uniq(c.Watch), uniq(c.Open)
	if len(c.Watch) > 16 {
		c.Watch = c.Watch[:16]
	}
	extra := []string{}
	for _, d := range c.Extra {
		if okDevice(d) && len(extra) < 4 {
			extra = append(extra, d)
		}
	}
	c.Extra = extra
	roles := map[string]string{}
	for id, r := range c.Roles {
		if (r == "stream" || r == "room") && len(id) < 200 {
			roles[id] = r
		}
	}
	c.Roles = roles
}

func okDevice(d string) bool {
	return d != "" && len(d) < 200 && !strings.ContainsAny(d, "\"\n\r") && !strings.HasPrefix(d, "-")
}

type usbIn struct {
	Device string
	Index  int
}

var winPair = regexp.MustCompile(`(?i)\bIN (\d+)-(\d+)\b.*WING`)

// usbInputs works out which audio input of this computer carries which of
// the console's USB channels. Windows shows the cable as stereo pairs
// ("IN 3-4 (... WING-USB)"); macOS and Linux show one device with every
// channel.
func usbInputs(devs []audioDevice) map[int]usbIn {
	out := map[int]usbIn{}
	for _, d := range devs {
		m := winPair.FindStringSubmatch(d.Name)
		if m == nil {
			continue
		}
		a, _ := strconv.Atoi(m[1])
		b, _ := strconv.Atoi(m[2])
		if a < 1 || b < a || b > maxUSB {
			continue
		}
		for n := a; n <= b; n++ {
			out[n] = usbIn{d.Name, n - a}
		}
	}
	if len(out) > 0 {
		return out
	}
	for _, d := range devs {
		if strings.Contains(strings.ToUpper(d.Name+" "+d.Kind), "WING") {
			for n := 1; n <= maxUSB; n++ {
				out[n] = usbIn{d.Name, n - 1}
			}
			break
		}
	}
	return out
}

type stripInfo struct {
	Name string
	Col  int
	Grp  string // a channel's input source
	In   int
}

type route struct {
	Grp string
	In  int
}

// mixKinds are the strips an output can take directly. They are stereo:
// the console numbers their sides 1,2 for the first, 3,4 for the second.
var mixKinds = []struct{ kind, grp, word string }{{"bus", "BUS", "Bus"}, {"main", "MAIN", "Main"}, {"mtx", "MTX", "Matrix"}}

type analyzer struct {
	s    *Server
	demo bool

	mu         sync.Mutex
	cfg        analyzerConfig
	devs       []audioDevice
	usb        map[int]usbIn
	audioErr   string
	console    string // the console's name once it has answered
	consoleErr string
	strips     map[string]stripInfo // "ch:1", "bus:3", ...
	routes     map[int]route        // what each watched USB channel carries now
	orig       map[int]route        // what it carried before the page first changed it
}

func newAnalyzer(s *Server, demo bool) *analyzer {
	a := &analyzer{s: s, demo: demo, strips: map[string]stripInfo{}, routes: map[int]route{}, orig: map[int]route{}}
	if b, err := os.ReadFile(a.configFile()); err == nil {
		json.Unmarshal(b, &a.cfg)
	}
	a.cfg.clean()
	return a
}

func (a *analyzer) configFile() string { return filepath.Join(a.s.Dir, "analyzer.json") }

func (a *analyzer) saveConfig() error {
	b, _ := json.MarshalIndent(a.cfg, "", "  ")
	return os.WriteFile(a.configFile(), append(b, '\n'), 0o644)
}

// findAudio lists this computer's audio inputs and, the first time, picks
// the USB channels to show: the first eight the console offers.
func (a *analyzer) findAudio(ctx context.Context) {
	var devs []audioDevice
	var err error
	if a.demo {
		devs = []audioDevice{{Name: demoDevice}}
	} else {
		devs, err = listAudioDevices(ctx, a.s.FFmpeg)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.devs, a.audioErr = devs, ""
	if a.demo {
		a.usb = map[int]usbIn{}
		for n := 1; n <= 8; n++ {
			a.usb[n] = usbIn{demoDevice, n - 1}
		}
	} else {
		a.usb = usbInputs(devs)
	}
	if err != nil {
		a.audioErr = err.Error()
	} else if len(a.usb) == 0 {
		a.audioErr = "This computer does not see the console's USB audio. Plug the console's USB cable into this computer (Windows also needs the WING USB driver), then reload the page."
	}
	if len(a.cfg.Watch) == 0 && len(a.cfg.Extra) == 0 {
		for n := 1; n <= 8; n++ {
			if _, ok := a.usb[n]; ok {
				a.cfg.Watch = append(a.cfg.Watch, n)
			}
		}
	}
}

func usbPath(n int, leaf string) string { return fmt.Sprintf("/io/out/USB/%d/%s", n, leaf) }

// readStrips reads every strip's name and colour, and each channel's input
// source, so the page can call a signal by the name the console gives it.
func (a *analyzer) readStrips(ctx context.Context) error {
	c, err := a.s.cons()
	if err != nil {
		return err
	}
	id, err := c.Hello(ctx)
	if err != nil {
		return err
	}
	strips := map[string]stripInfo{}
	text := func(path string) string {
		v, e := c.Get(ctx, path)
		if e != nil && err == nil {
			err = e
		}
		return strings.TrimSpace(v.s)
	}
	num := func(path string) int {
		v, e := c.Get(ctx, path)
		if e != nil && err == nil {
			err = e
		}
		return v.Int()
	}
	for _, k := range []string{"ch", "bus", "main", "mtx"} {
		for n := 1; n <= kindCount[k] && err == nil; n++ {
			p := stripRef{k, n}.Path()
			si := stripInfo{Name: text(p + "/name"), Col: num(p + "/col")}
			if k == "ch" {
				si.Grp, si.In = text(p+"/in/conn/grp"), num(p+"/in/conn/in")
			}
			strips[k+":"+strconv.Itoa(n)] = si
		}
	}
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.strips, a.console = strips, id.Name
	if a.console == "" {
		a.console = id.Model
	}
	a.mu.Unlock()
	return nil
}

// readRoutes reads what each watched USB channel carries right now.
func (a *analyzer) readRoutes(ctx context.Context) error {
	c, err := a.s.cons()
	if err != nil {
		return err
	}
	a.mu.Lock()
	watch := append([]int(nil), a.cfg.Watch...)
	a.mu.Unlock()
	routes := map[int]route{}
	for _, n := range watch {
		g, err := c.Get(ctx, usbPath(n, "grp"))
		if err != nil {
			return err
		}
		i, err := c.Get(ctx, usbPath(n, "in"))
		if err != nil {
			return err
		}
		routes[n] = route{strings.TrimSpace(g.s), i.Int()}
	}
	a.mu.Lock()
	a.routes = routes
	a.mu.Unlock()
	return nil
}

// watchConsole keeps the names and the routing fresh while the page is open.
func (a *analyzer) watchConsole(ctx context.Context) {
	var lastStrips time.Time
	for {
		if a.s.Address != "" {
			var err error
			rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			if time.Since(lastStrips) > 20*time.Second {
				if err = a.readStrips(rctx); err == nil {
					lastStrips = time.Now()
				}
			}
			if err == nil {
				err = a.readRoutes(rctx)
			}
			cancel()
			a.mu.Lock()
			if err != nil {
				a.consoleErr = err.Error()
			} else {
				a.consoleErr = ""
			}
			a.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

type slotView struct {
	ID     string `json:"id"`
	USB    int    `json:"usb,omitempty"`
	Device string `json:"device,omitempty"`
	Index  int    `json:"index"`
	Audio  bool   `json:"audio"` // this computer can hear it
	Name   string `json:"name"`
	Sub    string `json:"sub"`
	Color  int    `json:"color,omitempty"`
	Mix    bool   `json:"mix"` // a finished mix, not one instrument
	Role   string `json:"role,omitempty"`
	Open   bool   `json:"open"`
	Source string `json:"source,omitempty"`
}

type sourceView struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Sub   string `json:"sub"`
	Color int    `json:"color,omitempty"`
	Kind  string `json:"kind"`
}

type stateView struct {
	Version      string         `json:"version"`
	Mode         Mode           `json:"mode"`
	Demo         bool           `json:"demo,omitempty"`
	Console      string         `json:"console,omitempty"`
	ConsoleError string         `json:"consoleError,omitempty"`
	AudioError   string         `json:"audioError,omitempty"`
	CanPatch     bool           `json:"canPatch"`
	Changed      bool           `json:"changed"`
	Slots        []slotView     `json:"slots"`
	Sources      []sourceView   `json:"sources"`
	USB          []int          `json:"usb"`     // USB channels this computer can hear
	Devices      []string       `json:"devices"` // its other audio inputs
	Config       analyzerConfig `json:"config"`
}

func side(i int) string {
	if i%2 == 1 {
		return "L"
	}
	return "R"
}

// describe names what a route carries. Call with a.mu held.
func (a *analyzer) describe(r route) (name, sub, source string, col int, mix bool) {
	if r.Grp == "" {
		return "", "", "", 0, false
	}
	if r.Grp == "OFF" || r.In < 1 {
		return "Nothing", "off", "", 0, false
	}
	sub = r.Grp + " " + strconv.Itoa(r.In)
	for _, mk := range mixKinds {
		if r.Grp != mk.grp {
			continue
		}
		n := (r.In + 1) / 2
		id := mk.kind + ":" + strconv.Itoa(n)
		name = a.strips[id].Name
		if name == "" {
			name = mk.word + " " + strconv.Itoa(n)
		}
		return name + " " + side(r.In), sub, id + ":" + side(r.In), a.strips[id].Col, true
	}
	for n := 1; n <= kindCount["ch"]; n++ {
		id := "ch:" + strconv.Itoa(n)
		if si, ok := a.strips[id]; ok && si.Grp == r.Grp && si.In == r.In {
			name = si.Name
			if name == "" {
				name = "Channel " + strconv.Itoa(n)
			}
			return name, "CH " + strconv.Itoa(n) + " input · " + sub, id, si.Col, false
		}
	}
	return sub, "console input", "", 0, false
}

func (a *analyzer) state() stateView {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := stateView{Version: version, Mode: a.s.Mode, Demo: a.demo, Console: a.console, ConsoleError: a.consoleErr, AudioError: a.audioErr,
		Changed: len(a.orig) > 0, Slots: []slotView{}, Sources: []sourceView{}, USB: []int{}, Devices: []string{}, Config: a.cfg}
	st.CanPatch = a.s.Mode == ModeFull && a.console != "" && a.consoleErr == ""
	open := map[int]bool{}
	for _, n := range a.cfg.Open {
		open[n] = true
	}
	for _, n := range a.cfg.Watch {
		sl := slotView{ID: "usb:" + strconv.Itoa(n), USB: n, Open: open[n], Name: "USB " + strconv.Itoa(n), Sub: "console USB channel"}
		if in, ok := a.usb[n]; ok {
			sl.Device, sl.Index, sl.Audio = in.Device, in.Index, true
		}
		if r, ok := a.routes[n]; ok {
			if name, sub, src, col, mix := a.describe(r); name != "" {
				sl.Name, sl.Sub, sl.Source, sl.Color, sl.Mix = name, sub, src, col, mix
			}
		}
		sl.Role = a.cfg.Roles[sl.ID]
		st.Slots = append(st.Slots, sl)
	}
	have := map[string]bool{}
	for _, d := range a.devs {
		have[d.Name] = true
	}
	for _, d := range a.cfg.Extra {
		for i := 0; i < 2; i++ {
			sl := slotView{ID: "dev:" + d + ":" + strconv.Itoa(i), Device: d, Index: i, Audio: have[d], Name: d + " " + side(i+1), Sub: "audio input of this computer", Mix: true}
			sl.Role = a.cfg.Roles[sl.ID]
			st.Slots = append(st.Slots, sl)
		}
	}
	for n := range a.usb {
		st.USB = append(st.USB, n)
	}
	sort.Ints(st.USB)
	usbDev := map[string]bool{}
	for _, in := range a.usb {
		usbDev[in.Device] = true
	}
	for _, d := range a.devs {
		if !usbDev[d.Name] && okDevice(d.Name) {
			st.Devices = append(st.Devices, d.Name)
		}
	}
	for n := 1; n <= kindCount["ch"]; n++ {
		id := "ch:" + strconv.Itoa(n)
		si, ok := a.strips[id]
		if !ok || si.Grp == "" || si.Grp == "OFF" || si.In < 1 {
			continue
		}
		name := si.Name
		if name == "" {
			name = "Channel " + strconv.Itoa(n)
		}
		st.Sources = append(st.Sources, sourceView{ID: id, Name: name, Sub: "CH " + strconv.Itoa(n) + " · " + si.Grp + " " + strconv.Itoa(si.In), Color: si.Col, Kind: "Channels (the raw input, before EQ)"})
	}
	for _, mk := range mixKinds {
		for n := 1; n <= kindCount[mk.kind]; n++ {
			id := mk.kind + ":" + strconv.Itoa(n)
			si, ok := a.strips[id]
			if !ok {
				continue
			}
			name := si.Name
			if name == "" {
				name = mk.word + " " + strconv.Itoa(n)
			}
			for _, sd := range []string{"L", "R"} {
				st.Sources = append(st.Sources, sourceView{ID: id + ":" + sd, Name: name + " " + sd, Sub: mk.word + " " + strconv.Itoa(n), Color: si.Col, Kind: mk.word + " mixes"})
			}
		}
	}
	return st
}

// routeFor turns a source id from the page into what to patch.
func (a *analyzer) routeFor(source string) (route, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	parts := strings.Split(source, ":")
	bad := fmt.Errorf("%q is not a source the console offers", source)
	if len(parts) < 2 {
		return route{}, "", bad
	}
	n, err := strconv.Atoi(parts[1])
	if err != nil || n < 1 || n > kindCount[parts[0]] {
		return route{}, "", bad
	}
	si, ok := a.strips[parts[0]+":"+parts[1]]
	if !ok {
		return route{}, "", bad
	}
	if parts[0] == "ch" && len(parts) == 2 {
		if si.Grp == "" || si.Grp == "OFF" || si.In < 1 {
			return route{}, "", fmt.Errorf("channel %d has no input source to copy", n)
		}
		return route{si.Grp, si.In}, "CH " + strconv.Itoa(n) + " input", nil
	}
	for _, mk := range mixKinds {
		if parts[0] == mk.kind && len(parts) == 3 && (parts[2] == "L" || parts[2] == "R") {
			in := 2*n - 1
			if parts[2] == "R" {
				in = 2 * n
			}
			return route{mk.grp, in}, mk.word + " " + strconv.Itoa(n) + " " + parts[2], nil
		}
	}
	return route{}, "", bad
}

// setRoute points one USB channel at a console signal: two checked, logged
// changes (the source group, then the number inside it).
func (a *analyzer) setRoute(ctx context.Context, usb int, r route, reason string) error {
	c, err := a.s.cons()
	if err != nil {
		return err
	}
	for _, ch := range []struct {
		leaf string
		want any
	}{{"grp", r.Grp}, {"in", r.In}} {
		res := a.s.change(ctx, c, usbPath(usb, ch.leaf), ch.want, reason)
		if !res.OK {
			return errors.New(res.Error)
		}
	}
	return nil
}

func (a *analyzer) patch(ctx context.Context, usb int, source string) error {
	a.mu.Lock()
	open, watched := false, false
	for _, n := range a.cfg.Open {
		open = open || n == usb
	}
	for _, n := range a.cfg.Watch {
		watched = watched || n == usb
	}
	a.mu.Unlock()
	if !watched {
		return fmt.Errorf("USB %d is not one of the analyzer's channels", usb)
	}
	if !open {
		return refusal(fmt.Sprintf("USB %d is locked. Unlock it on the page first, and only if nothing else on this computer (streaming or recording software) takes its sound from it.", usb))
	}
	if err := checkChange(a.s.Mode, usbPath(usb, "grp")); err != nil {
		return err
	}
	want, what, err := a.routeFor(source)
	if err != nil {
		return err
	}
	if err := a.readRoutes(ctx); err != nil {
		return err
	}
	a.mu.Lock()
	before := a.routes[usb]
	a.mu.Unlock()
	err = a.setRoute(ctx, usb, want, "analyzer: USB "+strconv.Itoa(usb)+" now carries "+what)
	a.mu.Lock()
	if _, seen := a.orig[usb]; !seen && before.Grp != "" {
		a.orig[usb] = before
	}
	a.mu.Unlock()
	a.readRoutes(ctx)
	return err
}

// restore puts back what every changed USB channel carried when the
// analyzer started.
func (a *analyzer) restore(ctx context.Context) error {
	a.mu.Lock()
	orig := map[int]route{}
	for n, r := range a.orig {
		orig[n] = r
	}
	a.mu.Unlock()
	var first error
	for n, r := range orig {
		if err := a.setRoute(ctx, n, r, "analyzer: USB "+strconv.Itoa(n)+" put back"); err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		a.mu.Lock()
		delete(a.orig, n)
		a.mu.Unlock()
	}
	a.readRoutes(ctx)
	return first
}

// ---------------------------------------------------------------- audio

// liveArgs is the ffmpeg command that sends a device's sound to its
// standard output as it arrives: 16-bit WAV, all of the device's channels.
func liveArgs(device string) []string {
	in := ffmpegInput(device)
	if runtime.GOOS == "windows" {
		in = append([]string{"-audio_buffer_size", "50"}, in...)
	}
	args := append([]string{"-hide_banner", "-loglevel", "error", "-nostdin"}, in...)
	return append(args, "-c:a", "pcm_s16le", "-flush_packets", "1", "-f", "wav", "-")
}

// wavHeader reads a WAV header up to the start of the sound.
func wavHeader(r io.Reader) (rate, channels, bits int, err error) {
	var head [12]byte
	if _, err = io.ReadFull(r, head[:]); err != nil {
		return
	}
	if string(head[:4]) != "RIFF" || string(head[8:]) != "WAVE" {
		return 0, 0, 0, errors.New("not WAV audio")
	}
	for {
		var ch [8]byte
		if _, err = io.ReadFull(r, ch[:]); err != nil {
			return
		}
		size := int64(binary.LittleEndian.Uint32(ch[4:]))
		switch string(ch[:4]) {
		case "data":
			if channels < 1 || channels > 64 || rate < 8000 || bits != 16 {
				return 0, 0, 0, errors.New("unexpected audio format")
			}
			return
		case "fmt ":
			if size < 16 || size > 1024 {
				return 0, 0, 0, errors.New("bad WAV header")
			}
			f := make([]byte, size+size%2)
			if _, err = io.ReadFull(r, f); err != nil {
				return
			}
			channels = int(binary.LittleEndian.Uint16(f[2:]))
			rate = int(binary.LittleEndian.Uint32(f[4:]))
			bits = int(binary.LittleEndian.Uint16(f[14:]))
		default:
			if size > 1<<20 {
				return 0, 0, 0, errors.New("bad WAV header")
			}
			if _, err = io.CopyN(io.Discard, r, size+size%2); err != nil {
				return
			}
		}
	}
}

// demoStream makes eight steady test sounds, one per channel, so the page
// can be tried with no console attached.
func demoStream(ctx context.Context, w io.Writer, flush func(), idx []int) {
	const rate, block = 48000, 960
	base := []float64{110, 196, 330, 523, 82, 262, 440, 660}
	level := []float64{0.10, 0.05, 0.07, 0.04, 0.12, 0.25, 0.20, 0.03}
	buf := make([]byte, block*2*len(idx))
	tick := time.NewTicker(time.Second * block / rate)
	defer tick.Stop()
	for t := 0; ; t += block {
		for i := 0; i < block; i++ {
			sec := float64(t+i) / rate
			for k, c := range idx {
				c %= len(base)
				swell := 0.6 + 0.4*math.Sin(2*math.Pi*sec*(0.2+0.07*float64(c)))
				v := 0.0
				for h := 1; h <= 6; h++ {
					v += math.Sin(2*math.Pi*base[c]*float64(h)*sec) / float64(h)
				}
				binary.LittleEndian.PutUint16(buf[(i*len(idx)+k)*2:], uint16(int16(v*level[c]*swell*20000)))
			}
		}
		if _, err := w.Write(buf); err != nil {
			return
		}
		flush()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (a *analyzer) audio(w http.ResponseWriter, r *http.Request) {
	device := r.URL.Query().Get("device")
	var idx []int
	for _, p := range strings.Split(r.URL.Query().Get("ch"), ",") {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n >= 64 || len(idx) >= 16 {
			http.Error(w, "bad channel list", http.StatusBadRequest)
			return
		}
		idx = append(idx, n)
	}
	a.mu.Lock()
	known := false
	for _, d := range a.devs {
		known = known || d.Name == device
	}
	a.mu.Unlock()
	if !known || !okDevice(device) {
		http.Error(w, "not an audio input of this computer", http.StatusBadRequest)
		return
	}
	flusher, _ := w.(http.Flusher)
	flush := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}
	head := func(rate int) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Rate", strconv.Itoa(rate))
		w.Header().Set("X-Channels", strconv.Itoa(len(idx)))
		w.WriteHeader(http.StatusOK)
	}
	if a.demo {
		head(48000)
		demoStream(r.Context(), w, flush, idx)
		return
	}
	if _, err := exec.LookPath(a.s.FFmpeg); err != nil {
		http.Error(w, noFFmpeg, http.StatusBadGateway)
		return
	}
	args := liveArgs(device)
	if a.s.liveArgs != nil {
		args = a.s.liveArgs(device)
	}
	cmd := exec.CommandContext(r.Context(), a.s.FFmpeg, args...)
	var errText strings.Builder
	cmd.Stderr = &errText
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		http.Error(w, "could not start listening: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer cmd.Wait()
	defer cmd.Process.Kill()
	br := bufio.NewReaderSize(out, 1<<16)
	rate, channels, _, err := wavHeader(br)
	if err != nil {
		msg := strings.TrimSpace(errText.String())
		if len(msg) > 300 {
			msg = msg[len(msg)-300:]
		}
		http.Error(w, fmt.Sprintf("could not listen to %q: %s %s", device, err, msg), http.StatusBadGateway)
		return
	}
	for _, c := range idx {
		if c >= channels {
			http.Error(w, fmt.Sprintf("%q has %d channels, not %d", device, channels, c+1), http.StatusBadRequest)
			return
		}
	}
	head(rate)
	frames := rate / 50
	in := make([]byte, frames*channels*2)
	pick := make([]byte, frames*len(idx)*2)
	for {
		if _, err := io.ReadFull(br, in); err != nil {
			return
		}
		for f := 0; f < frames; f++ {
			for k, c := range idx {
				copy(pick[(f*len(idx)+k)*2:], in[(f*channels+c)*2:(f*channels+c)*2+2])
			}
		}
		if _, err := w.Write(pick); err != nil {
			return
		}
		flush()
	}
}

// ---------------------------------------------------------------- web

func loopbackHost(host string) bool {
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		h = host
	}
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

func (a *analyzer) handler() http.Handler {
	pages, _ := fs.Sub(analyzerFiles, "analyzer")
	mux := http.NewServeMux()
	files := http.FileServer(http.FS(pages))
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		files.ServeHTTP(w, r)
	}))
	reply := func(w http.ResponseWriter, err error) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if err != nil {
			code := http.StatusBadRequest
			var ref refusal
			if errors.As(err, &ref) {
				code = http.StatusForbidden
			}
			w.WriteHeader(code)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		json.NewEncoder(w).Encode(a.state())
	}
	post := func(into any, do func(ctx context.Context) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.Header.Get("X-Jamix") == "" {
				reply(w, errors.New("this needs a request from the analyzer page"))
				return
			}
			dec := json.NewDecoder(io.LimitReader(r.Body, 1<<16))
			dec.DisallowUnknownFields()
			if err := dec.Decode(into); err != nil {
				reply(w, fmt.Errorf("bad request: %w", err))
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
			defer cancel()
			reply(w, do(ctx))
		}
	}
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) { reply(w, nil) })
	mux.HandleFunc("/api/audio", a.audio)
	var p struct {
		USB    int    `json:"usb"`
		Source string `json:"source"`
	}
	var reqMu sync.Mutex // one change at a time; the request bodies below are shared
	locked := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { reqMu.Lock(); defer reqMu.Unlock(); h(w, r) }
	}
	mux.HandleFunc("/api/patch", locked(post(&p, func(ctx context.Context) error { return a.patch(ctx, p.USB, p.Source) })))
	var none struct{}
	mux.HandleFunc("/api/restore", locked(post(&none, func(ctx context.Context) error { return a.restore(ctx) })))
	var cfg analyzerConfig
	mux.HandleFunc("/api/config", locked(func(w http.ResponseWriter, r *http.Request) {
		cfg = analyzerConfig{}
		post(&cfg, func(ctx context.Context) error {
			cfg.clean()
			a.mu.Lock()
			a.cfg = cfg
			err := a.saveConfig()
			a.mu.Unlock()
			if a.s.Address != "" {
				a.readRoutes(ctx)
			}
			return err
		})(w, r)
	}))
	// Only this computer's own browser, on the page jamix served, may talk
	// to it: that keeps another website from reading the room's sound or
	// changing the console through the visitor's browser.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackHost(r.Host) {
			http.Error(w, "the analyzer only answers on this computer", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host {
			http.Error(w, "the analyzer only answers its own page", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if cmd.Start() == nil {
		go cmd.Wait()
	}
}

func runAnalyzer(ctx context.Context, args []string, defaultDir string, out io.Writer) int {
	fl := flag.NewFlagSet("jamix analyzer", flag.ExitOnError)
	console := fl.String("console", os.Getenv("JAMIX_CONSOLE"), "console IP address; empty: the saved one, else search this network")
	modeFlag := fl.String("mode", os.Getenv("JAMIX_MODE"), "readonly or full; empty: the saved one, else readonly")
	dir := fl.String("dir", defaultDir, "folder for jamix's files")
	ffmpeg := fl.String("ffmpeg", "", "path to ffmpeg, if it is not next to jamix or on the PATH")
	port := fl.Int("port", 8090, "port on this computer for the page")
	noOpen := fl.Bool("no-open", false, "do not open the page in the browser")
	demo := fl.Bool("demo", false, "test tones instead of the console's sound, to try the page with nothing plugged in")
	fl.Parse(args)
	saved := loadSettings(*dir)
	if *console == "" {
		*console = saved.Console
	}
	if *modeFlag == "" {
		*modeFlag = saved.Mode
	}
	mode, err := parseMode(*modeFlag)
	if err != nil {
		fmt.Fprintln(out, err)
		return 2
	}
	if *console == "" {
		fmt.Fprintln(out, "Looking for a console on this network...")
		if found := discover(discoverTargets(), time.Second); len(found) > 0 {
			*console = found[0].IP
			fmt.Fprintf(out, "Found %s at %s.\n", found[0].Name, found[0].IP)
		} else {
			fmt.Fprintln(out, "No console answered. The analyzer still shows the sound, with USB channel numbers instead of names. To connect later: jamix setup")
		}
	}
	s, err := NewServer(*dir, mode, *console, *ffmpeg)
	if err != nil {
		fmt.Fprintln(out, "jamix:", err)
		return 1
	}
	a := newAnalyzer(s, *demo)
	a.findAudio(ctx)
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(*port)))
	if err != nil {
		fmt.Fprintf(out, "Port %d on this computer is taken (is the analyzer already running?). Try: jamix analyzer --port %d\n", *port, *port+1)
		return 1
	}
	go a.watchConsole(ctx)
	url := "http://" + ln.Addr().String()
	fmt.Fprintf(out, "jamix %s analyzer: %s   (mode %s)\nLeave this window open while you use the page. Close it, or press Ctrl+C, to stop.\n", version, url, mode)
	if !*noOpen {
		openBrowser(url)
	}
	srv := &http.Server{Handler: a.handler()}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(out, "jamix:", err)
		return 1
	}
	return 0
}
