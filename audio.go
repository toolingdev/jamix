package main

// Listening: record a few seconds with ffmpeg, then measure level, loudness
// and tone. The numbers are what an agent needs to tie "it sounds thin" to a
// frequency range; they do not replace ears in the room.

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/cmplx"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---------------------------------------------------------------- WAV

type wav struct {
	Rate     int
	Channels [][]float64 // one slice per channel, -1..1
}

func readWAV(file string) (*wav, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, fmt.Errorf("%s is not a WAV file", file)
	}
	var format, nch, bits, rate int
	var data []byte
	for off := 12; off+8 <= len(b); {
		id := string(b[off : off+4])
		n := int(binary.LittleEndian.Uint32(b[off+4:]))
		body := off + 8
		end := body + n
		if end > len(b) || n < 0 { // ffmpeg leaves the size open when piped
			end = len(b)
		}
		switch id {
		case "fmt ":
			if end-body < 16 {
				return nil, errors.New("bad WAV header")
			}
			format = int(binary.LittleEndian.Uint16(b[body:]))
			nch = int(binary.LittleEndian.Uint16(b[body+2:]))
			rate = int(binary.LittleEndian.Uint32(b[body+4:]))
			bits = int(binary.LittleEndian.Uint16(b[body+14:]))
			if format == 0xFFFE && end-body >= 26 { // extensible: real format in the sub-format
				format = int(binary.LittleEndian.Uint16(b[body+24:]))
			}
		case "data":
			data = b[body:end]
		}
		off = end + n&1
		if id == "data" {
			break
		}
	}
	if nch == 0 || rate == 0 || data == nil {
		return nil, fmt.Errorf("%s has no audio", file)
	}
	bps := bits / 8
	if !(format == 1 && (bps == 2 || bps == 3 || bps == 4)) && !(format == 3 && bps == 4) {
		return nil, fmt.Errorf("%s: WAV format %d with %d bits is not supported (use 16, 24 or 32 bit PCM)", file, format, bits)
	}
	frames := len(data) / (bps * nch)
	w := &wav{Rate: rate, Channels: make([][]float64, nch)}
	for c := range w.Channels {
		w.Channels[c] = make([]float64, frames)
	}
	for i := 0; i < frames; i++ {
		for c := 0; c < nch; c++ {
			p := data[(i*nch+c)*bps:]
			var v float64
			switch {
			case format == 3:
				v = float64(math.Float32frombits(binary.LittleEndian.Uint32(p)))
			case bps == 2:
				v = float64(int16(binary.LittleEndian.Uint16(p))) / 32768
			case bps == 3:
				v = float64(int32(uint32(p[0])<<8|uint32(p[1])<<16|uint32(p[2])<<24)>>8) / 8388608
			default:
				v = float64(int32(binary.LittleEndian.Uint32(p))) / 2147483648
			}
			w.Channels[c][i] = v
		}
	}
	return w, nil
}

// ---------------------------------------------------------------- maths

func db(power float64) float64 { return 10 * math.Log10(power+1e-20) }

func round1(f float64) float64 { return math.Round(f*10) / 10 }

func fft(a []complex128) {
	n := len(a)
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			a[i], a[j] = a[j], a[i]
		}
	}
	for size := 2; size <= n; size <<= 1 {
		w := cmplx.Rect(1, -2*math.Pi/float64(size))
		for s := 0; s < n; s += size {
			x := complex(1, 0)
			for k := 0; k < size/2; k++ {
				u, v := a[s+k], a[s+k+size/2]*x
				a[s+k], a[s+k+size/2] = u+v, u-v
				x *= w
			}
		}
	}
}

type biquad struct{ b0, b1, b2, a1, a2 float64 }

func (q biquad) run(x []float64) []float64 {
	y := make([]float64, len(x))
	var x1, x2, y1, y2 float64
	for i, v := range x {
		o := q.b0*v + q.b1*x1 + q.b2*x2 - q.a1*y1 - q.a2*y2
		x2, x1, y2, y1 = x1, v, y1, o
		y[i] = o
	}
	return y
}

// kWeight is the ITU-R BS.1770 loudness weighting at any sample rate.
func kWeight(x []float64, rate int) []float64 {
	fs := float64(rate)
	// stage 1: high shelf, +4 dB above about 1.7 kHz
	g, q, f0 := 3.999843853973347, 0.7071752369554196, 1681.974450955533
	k := math.Tan(math.Pi * f0 / fs)
	vh, vb := math.Pow(10, g/20), math.Pow(math.Pow(10, g/20), 0.4996667741545416)
	a0 := 1 + k/q + k*k
	s1 := biquad{(vh + vb*k/q + k*k) / a0, 2 * (k*k - vh) / a0, (vh - vb*k/q + k*k) / a0, 2 * (k*k - 1) / a0, (1 - k/q + k*k) / a0}
	// stage 2: high pass at about 38 Hz
	q, f0 = 0.5003270373238773, 38.13547087602444
	k = math.Tan(math.Pi * f0 / fs)
	a0 = 1 + k/q + k*k
	s2 := biquad{1, -2, 1, 2 * (k*k - 1) / a0, (1 - k/q + k*k) / a0}
	return s2.run(s1.run(x))
}

// loudness is the gated integrated loudness of one channel, in LUFS.
func loudness(x []float64, rate int) (float64, bool) {
	y := kWeight(x, rate)
	block, hop := rate*4/10, rate/10
	if len(y) < block {
		return 0, false
	}
	var ms []float64
	for s := 0; s+block <= len(y); s += hop {
		sum := 0.0
		for _, v := range y[s : s+block] {
			sum += v * v
		}
		ms = append(ms, sum/float64(block))
	}
	lk := func(p float64) float64 { return -0.691 + 10*math.Log10(p+1e-20) }
	mean := func(gate float64) (float64, int) {
		sum, n := 0.0, 0
		for _, p := range ms {
			if lk(p) > gate {
				sum += p
				n++
			}
		}
		if n == 0 {
			return 0, 0
		}
		return sum / float64(n), n
	}
	p, n := mean(-70)
	if n == 0 {
		return 0, false
	}
	p, n = mean(lk(p) - 10)
	if n == 0 {
		return 0, false
	}
	return lk(p), true
}

// ---------------------------------------------------------------- measure

type Band struct {
	Hz int     `json:"hz"`
	DB float64 `json:"db"` // relative to the 400 Hz - 1.3 kHz average
}

type Measurement struct {
	File     string   `json:"file"`
	Channel  int      `json:"channel"`
	Seconds  float64  `json:"seconds"`
	Silent   bool     `json:"silent"`
	PeakDB   float64  `json:"peak_dbfs"`
	RMSDB    float64  `json:"rms_dbfs"`
	ActiveDB float64  `json:"level_while_sounding_dbfs"`
	FloorDB  float64  `json:"quiet_moments_dbfs"`
	LUFS     *float64 `json:"loudness_lufs,omitempty"`
	Clipping bool     `json:"clipping"`
	// Share of the energy between 80 Hz and 10 kHz, in dB.
	Shape map[string]float64 `json:"tone_shape_db"`
	Bands []Band             `json:"third_octave_bands"`
	Notes []string           `json:"notes,omitempty"`
}

var shapeBands = []struct {
	name   string
	lo, hi float64
}{
	{"low_80_200", 80, 200}, {"body_200_500", 200, 500}, {"mid_500_1500", 500, 1500},
	{"presence_1500_4000", 1500, 4000}, {"air_4000_10000", 4000, 10000},
}

const fftN = 8192

// silentBelow: a recording that never peaks above this is noise floor, not
// a signal (an open but idle microphone input sits around -65 dBFS).
const silentBelow = -60.0

func measure(x []float64, rate int) Measurement {
	m := Measurement{Seconds: round1(float64(len(x)) / float64(rate))}
	peak, sum := 0.0, 0.0
	clipped := 0
	for _, v := range x {
		a := math.Abs(v)
		if a > peak {
			peak = a
		}
		if a >= 0.999 {
			clipped++
		}
		sum += v * v
	}
	m.PeakDB = round1(20 * math.Log10(peak+1e-10))
	m.RMSDB = round1(db(sum / float64(max(len(x), 1))))
	m.Clipping = clipped >= 3
	if m.PeakDB < silentBelow || len(x) < fftN {
		if m.Silent = m.PeakDB < silentBelow; m.Silent {
			m.Notes = append(m.Notes, "nothing louder than background noise: nothing was sounding, or this input is muted, unplugged or not routed here")
		}
		if len(x) < fftN {
			m.Notes = append(m.Notes, "too short to measure tone")
		}
		return m
	}
	// 50 ms frames: how loud it is while something sounds, and in the gaps
	fl := rate / 20
	var lv []float64
	for s := 0; s+fl <= len(x); s += fl {
		e := 0.0
		for _, v := range x[s : s+fl] {
			e += v * v
		}
		lv = append(lv, db(e/float64(fl)))
	}
	sorted := append([]float64(nil), lv...)
	sort.Float64s(sorted)
	top := sorted[len(sorted)*95/100]
	m.FloorDB = round1(sorted[len(sorted)/10])
	act, an := 0.0, 0
	for _, l := range lv {
		if l > top-20 {
			act += math.Pow(10, l/10)
			an++
		}
	}
	m.ActiveDB = round1(db(act / float64(max(an, 1))))
	if l, ok := loudness(x, rate); ok {
		l = round1(l)
		m.LUFS = &l
	}
	// average spectrum of the sounding parts
	win := make([]float64, fftN)
	for i := range win {
		win[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(fftN))
	}
	power := make([]float64, fftN/2+1)
	buf := make([]complex128, fftN)
	blocks := 0
	for s := 0; s+fftN <= len(x); s += fftN / 2 {
		e := 0.0
		for _, v := range x[s : s+fftN] {
			e += v * v
		}
		if db(e/fftN) < top-20 {
			continue
		}
		for i := range buf {
			buf[i] = complex(x[s+i]*win[i], 0)
		}
		fft(buf)
		for i := range power {
			power[i] += real(buf[i])*real(buf[i]) + imag(buf[i])*imag(buf[i])
		}
		blocks++
	}
	if blocks == 0 {
		m.Notes = append(m.Notes, "nothing loud enough to measure tone")
		return m
	}
	hz := float64(rate) / fftN
	band := func(lo, hi float64) float64 {
		s := 0.0
		for i := int(math.Ceil(lo / hz)); i < len(power) && float64(i)*hz < hi; i++ {
			s += power[i]
		}
		return s
	}
	total := band(80, 10000)
	m.Shape = map[string]float64{}
	for _, b := range shapeBands {
		m.Shape[b.name] = round1(db(band(b.lo, b.hi) / (total + 1e-30)))
	}
	var raw []float64
	var centers []float64
	for n := 0; ; n++ {
		lo := 56.1 * math.Pow(2, float64(n)/3)
		hi := lo * math.Pow(2, 1.0/3)
		if hi > 14500 || hi > float64(rate)/2 {
			break
		}
		centers = append(centers, math.Sqrt(lo*hi))
		raw = append(raw, db(band(lo, hi)))
	}
	// 0 dB = the average third-octave band between 400 Hz and 1.3 kHz (by energy)
	rn := 0
	for _, c := range centers {
		if c >= 400 && c <= 1300 {
			rn++
		}
	}
	ref := db(band(400, 1300) / float64(max(rn, 1)))
	for i, c := range centers {
		m.Bands = append(m.Bands, Band{Hz: niceHz(c), DB: round1(raw[i] - ref)})
	}
	if m.Clipping {
		m.Notes = append(m.Notes, "samples at full scale: this recording is clipping")
	}
	return m
}

func niceHz(c float64) int {
	std := []int{63, 80, 100, 125, 160, 200, 250, 315, 400, 500, 630, 800, 1000, 1250, 1600, 2000, 2500, 3150, 4000, 5000, 6300, 8000, 10000, 12500}
	best := std[0]
	for _, s := range std {
		if math.Abs(float64(s)-c) < math.Abs(float64(best)-c) {
			best = s
		}
	}
	return best
}

type Comparison struct {
	A, B       Measurement        `json:"-"`
	LevelDB    float64            `json:"level_b_minus_a_db"`
	LoudnessLU *float64           `json:"loudness_b_minus_a_lu,omitempty"`
	Shape      map[string]float64 `json:"tone_shape_b_minus_a_db"`
	Bands      []Band             `json:"third_octave_b_minus_a_db"`
	Reading    []string           `json:"reading"`
}

func compare(a, b Measurement) Comparison {
	c := Comparison{A: a, B: b, LevelDB: round1(b.ActiveDB - a.ActiveDB), Shape: map[string]float64{}}
	if a.LUFS != nil && b.LUFS != nil {
		d := round1(*b.LUFS - *a.LUFS)
		c.LoudnessLU = &d
	}
	words := map[string]string{"low_80_200": "low end", "body_200_500": "body", "mid_500_1500": "mids", "presence_1500_4000": "presence", "air_4000_10000": "air"}
	for _, s := range shapeBands {
		d := round1(b.Shape[s.name] - a.Shape[s.name])
		c.Shape[s.name] = d
		if math.Abs(d) >= 3 {
			more := "more"
			if d < 0 {
				more = "less"
			}
			c.Reading = append(c.Reading, fmt.Sprintf("B has %.0f dB %s %s than A", math.Abs(d), more, words[s.name]))
		}
	}
	for i := range a.Bands {
		if i < len(b.Bands) {
			c.Bands = append(c.Bands, Band{a.Bands[i].Hz, round1(b.Bands[i].DB - a.Bands[i].DB)})
		}
	}
	if len(c.Reading) == 0 {
		c.Reading = []string{"the two are within 3 dB of each other in every range"}
	}
	return c
}

// ---------------------------------------------------------------- capture

type audioDevice struct {
	Name string `json:"name"`
	Kind string `json:"kind,omitempty"`
}

func ffmpegInput(device string) []string {
	switch runtime.GOOS {
	case "windows":
		return []string{"-f", "dshow", "-i", "audio=" + device}
	case "darwin":
		return []string{"-f", "avfoundation", "-i", ":" + device}
	}
	if device == "" {
		device = "default"
	}
	return []string{"-f", "alsa", "-i", device}
}

var (
	alsaCard = regexp.MustCompile(`^\s*(\d+)\s+\[(\S+)\s*\]:\s*(.+)$`)
	alsaPCM  = regexp.MustCompile(`^(\d+)-(\d+):\s*([^:]*):.*capture`)
)

// alsaDevices turns /proc/asound/cards and /proc/asound/pcm into the
// inputs Linux can record from. "plughw" lets ALSA convert formats, and
// naming the card (not its number) survives a reboot.
func alsaDevices(cards, pcm string) []audioDevice {
	type card struct{ id, name string }
	byNum := map[string]card{}
	for _, ln := range strings.Split(cards, "\n") {
		if m := alsaCard.FindStringSubmatch(ln); m != nil {
			n := m[3]
			if i := strings.Index(n, " - "); i >= 0 {
				n = n[i+3:]
			}
			byNum[strings.TrimLeft(m[1], "0")] = card{m[2], strings.TrimSpace(n)}
		}
	}
	devs := []audioDevice{{Name: "default", Kind: "the system's default input"}}
	for _, ln := range strings.Split(pcm, "\n") {
		m := alsaPCM.FindStringSubmatch(strings.TrimSpace(ln))
		if m == nil {
			continue
		}
		c, ok := byNum[strings.TrimLeft(m[1], "0")]
		if !ok {
			continue
		}
		dev := strings.TrimLeft(m[2], "0")
		if dev == "" {
			dev = "0"
		}
		devs = append(devs, audioDevice{Name: "plughw:CARD=" + c.id + ",DEV=" + dev, Kind: c.name})
	}
	return devs
}

var (
	dshowLine = regexp.MustCompile(`"([^"]+)"\s+\(audio\)`)
	avfLine   = regexp.MustCompile(`\[(\d+)\]\s+(.+)$`)
)

// listAudioDevices asks ffmpeg what this computer can record from.
func listAudioDevices(ctx context.Context, ffmpeg string) ([]audioDevice, error) {
	var args []string
	switch runtime.GOOS {
	case "windows":
		args = []string{"-hide_banner", "-list_devices", "true", "-f", "dshow", "-i", "dummy"}
	case "darwin":
		args = []string{"-hide_banner", "-f", "avfoundation", "-list_devices", "true", "-i", ""}
	default:
		cards, _ := os.ReadFile("/proc/asound/cards")
		pcm, _ := os.ReadFile("/proc/asound/pcm")
		return alsaDevices(string(cards), string(pcm)), nil
	}
	out, _ := exec.CommandContext(ctx, ffmpeg, args...).CombinedOutput() // ffmpeg exits non-zero after listing
	var devs []audioDevice
	inAudio := runtime.GOOS != "darwin"
	for _, ln := range strings.Split(string(out), "\n") {
		ln = strings.TrimSpace(ln)
		if runtime.GOOS == "darwin" {
			if strings.Contains(ln, "AVFoundation audio devices") {
				inAudio = true
				continue
			}
			if strings.Contains(ln, "AVFoundation video devices") {
				inAudio = false
				continue
			}
			if m := avfLine.FindStringSubmatch(ln); inAudio && m != nil {
				devs = append(devs, audioDevice{Name: m[2]})
			}
			continue
		}
		if m := dshowLine.FindStringSubmatch(ln); m != nil {
			devs = append(devs, audioDevice{Name: m[1]})
		}
	}
	if len(devs) == 0 {
		if _, err := exec.LookPath(ffmpeg); err != nil {
			return nil, errors.New(noFFmpeg)
		}
		return nil, errors.New("ffmpeg found no audio inputs on this computer")
	}
	return devs, nil
}

const maxCaptureSeconds = 60

// captureOutput is how every recording is written: a 24-bit WAV, with the
// device's own sample rate and channel count.
func captureOutput(seconds float64, file string) []string {
	return []string{"-t", strconv.FormatFloat(seconds, 'f', 1, 64), "-c:a", "pcm_s24le", file}
}

// captureAudio records seconds from device into file (24-bit WAV).
func captureAudio(ctx context.Context, ffmpeg, device string, seconds float64, file string) error {
	if seconds <= 0 || seconds > maxCaptureSeconds {
		return fmt.Errorf("record between 1 and %d seconds", maxCaptureSeconds)
	}
	if strings.ContainsAny(device, "\"\n\r") || strings.HasPrefix(device, "-") {
		return fmt.Errorf("%q is not a device name", device)
	}
	if _, err := exec.LookPath(ffmpeg); err != nil {
		return errors.New(noFFmpeg)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds+20)*time.Second)
	defer cancel()
	args := append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}, ffmpegInput(device)...)
	args = append(args, captureOutput(seconds, file)...)
	out, err := exec.CommandContext(ctx, ffmpeg, args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 400 {
			msg = msg[len(msg)-400:]
		}
		return fmt.Errorf("recording from %q failed: %s (use the audio_devices tool to see the exact device names)", device, msg)
	}
	return nil
}
