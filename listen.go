package main

// Listening beyond one recording: the tempo of a recording, the console's
// own meters, and recording several inputs at the same moment.

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"sort"
	"strconv"
	"sync"
	"time"
)

// ------------------------------------------------------------------ tempo

type tempoCandidate struct {
	BPM      float64 `json:"bpm"`
	Strength float64 `json:"strength"` // 0..1, share of the rhythm this pulse explains
}

type Tempo struct {
	File       string           `json:"file"`
	Channel    int              `json:"channel"`
	BPM        float64          `json:"tempo_bpm,omitempty"`
	BeatMS     int              `json:"beat_ms,omitempty"`
	Confident  bool             `json:"confident"`
	Candidates []tempoCandidate `json:"candidates,omitempty"`
	Notes      []string         `json:"notes,omitempty"`
}

const (
	tempoMinBPM = 50.0
	tempoMaxBPM = 200.0
)

// octave says two tempos are the same pulse counted at double or half
// speed (or four times): either is a fair way to count the song.
func octave(a, b float64) bool {
	r := a / b
	if r < 1 {
		r = 1 / r
	}
	return math.Abs(r-1) < 0.05 || math.Abs(r-2) < 0.1 || math.Abs(r-4) < 0.2
}

// estimateTempo finds the steady pulse in x: how often the level jumps up
// (a strum, a drum hit, a consonant) and at what spacing those jumps repeat.
func estimateTempo(x []float64, rate int) Tempo {
	var t Tempo
	if float64(len(x))/float64(rate) < 8 {
		t.Notes = append(t.Notes, "too short for a tempo: record at least 15 seconds of steady playing")
		return t
	}
	hop := rate / 200 // 5 ms
	if hop < 1 {
		hop = 1
	}
	fps := float64(rate) / float64(hop)
	n := len(x) / hop
	env := make([]float64, n)
	for i := 0; i < n; i++ {
		e := 0.0
		for _, v := range x[i*hop : (i+1)*hop] {
			e += v * v
		}
		// amplitude, not decibels: a strong beat must count for more than a weak one
		env[i] = math.Sqrt(e / float64(hop))
	}
	// onsets: how much louder each moment is than 20 ms before, smoothed
	on := make([]float64, n)
	mean := 0.0
	for i := 4; i < n; i++ {
		if d := env[i] - env[i-4]; d > 0 {
			on[i] = d
		}
		mean += on[i]
	}
	mean /= float64(n)
	energy := 0.0
	for i := range on {
		on[i] -= mean
		energy += on[i] * on[i]
	}
	if energy < 1e-9 {
		t.Notes = append(t.Notes, "no rhythm found: the level never changes")
		return t
	}
	ac := func(lag float64) float64 {
		l := int(math.Round(lag))
		if l < 1 || l >= n {
			return 0
		}
		s := 0.0
		for i := l; i < n; i++ {
			s += on[i] * on[i-l]
		}
		// scale for the shorter overlap, so a slow pulse is not marked down
		return s / energy * float64(n) / float64(n-l)
	}
	type cand struct{ bpm, score float64 }
	var all []cand
	for bpm := tempoMinBPM; bpm <= tempoMaxBPM; bpm += 0.5 {
		lag := fps * 60 / bpm
		// a real beat also repeats at two and three beats
		s := (ac(lag) + ac(2*lag) + ac(3*lag)) / 3
		all = append(all, cand{bpm, s})
	}
	// local maxima only
	var peaks []cand
	for i := 1; i+1 < len(all); i++ {
		if all[i].score > 0 && all[i].score >= all[i-1].score && all[i].score > all[i+1].score {
			peaks = append(peaks, all[i])
		}
	}
	if len(peaks) == 0 {
		t.Notes = append(t.Notes, "no steady pulse found")
		return t
	}
	// The same pulse can be counted at its speed, at half or at double, and
	// eighth-note strumming makes the double nearly as strong as the beat.
	// Among those counts of the strongest pulse, lean toward the speed most
	// songs are counted at; a fast song may therefore come out at half.
	weight := func(bpm float64) float64 {
		o := math.Log2(bpm / 90)
		return math.Exp(-o * o / (2 * 0.7 * 0.7))
	}
	var lead cand
	for _, p := range peaks {
		if p.score > lead.score {
			lead = p
		}
	}
	rank := func(p cand) float64 {
		if octave(p.bpm, lead.bpm) {
			return 10 + p.score*weight(p.bpm)
		}
		return p.score
	}
	// the chosen count first, then the other pulses by strength
	sort.Slice(peaks, func(i, j int) bool { return rank(peaks[i]) > rank(peaks[j]) })
	rest := peaks[1:]
	sort.Slice(rest, func(i, j int) bool { return rest[i].score > rest[j].score })
	for _, p := range peaks {
		dup := false
		for _, c := range t.Candidates {
			if math.Abs(c.BPM-p.bpm) < 0.04*p.bpm {
				dup = true
			}
		}
		if !dup && len(t.Candidates) < 4 {
			t.Candidates = append(t.Candidates, tempoCandidate{BPM: round1(p.bpm), Strength: math.Round(p.score*100) / 100})
		}
	}
	best := t.Candidates[0]
	t.BPM = math.Round(best.BPM)
	t.BeatMS = int(math.Round(60000 / best.BPM))
	// Confident when the pulse is clear and nothing but its own double or
	// half comes close. A rival at one and a half times the speed means the
	// rhythm can be heard two ways, and only a person can say which.
	t.Confident = best.Strength >= 0.08
	for _, c := range t.Candidates[1:] {
		if !octave(c.BPM, best.BPM) && c.Strength > 0.8*best.Strength {
			t.Confident = false
		}
	}
	if !t.Confident {
		t.Notes = append(t.Notes, "not a clear pulse: treat this as a guess, and ask the players or record a steadier passage")
	}
	t.Notes = append(t.Notes, "beat_ms is one beat: a delay effect set to it repeats on the beat (half of it for eighth notes). The tempo may be counted at double or half this number.")
	return t
}

// ----------------------------------------------------------------- meters

const (
	nativePort       = 2222
	maxMeterStrips   = 40
	maxMeterSeconds  = 30
	meterRenewPeriod = 3 * time.Second
)

type MeterReading struct {
	Strip      string  `json:"strip"`
	Name       string  `json:"name,omitempty"`
	InPeak     float64 `json:"in_peak_db"`
	InAvg      float64 `json:"in_average_db"`
	OutPeak    float64 `json:"out_peak_db"`
	OutAvg     float64 `json:"out_average_db"`
	GateOpen   *int    `json:"gate_open_percent,omitempty"`
	CompActive *int    `json:"compressor_active_percent,omitempty"`
}

type meterSum struct {
	n                 int
	inPk, outPk       float64
	inPow, outPow     float64
	gateOpen, dynBusy int
}

// readMeters asks the console for its own meters for a short while. The
// console sends them as UDP to a port we name over the native protocol.
func readMeters(ctx context.Context, addr string, strips []stripRef, d time.Duration) ([]meterSum, int, error) {
	pc, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return nil, 0, err
	}
	defer pc.Close()
	port := pc.LocalAddr().(*net.UDPAddr).Port
	dl := net.Dialer{Timeout: 4 * time.Second}
	conn, err := dl.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, 0, fmt.Errorf("the console's meter connection (%s) did not answer: %v", addr, err)
	}
	defer conn.Close()
	go io.Copy(io.Discard, conn) // the console also pushes changes here; not needed
	enc := newNRPEncoder()
	id := uint32(time.Now().UnixNano())&0x7FFFFFFF | 1
	if _, err := conn.Write(enc.frame(chanMeters, meterRequest(id, port, strips))); err != nil {
		return nil, 0, err
	}
	words := 0
	for _, s := range strips {
		words += meterWords(s)
	}
	sums := make([]meterSum, len(strips))
	for i := range sums {
		sums[i].inPk, sums[i].outPk = -200, -200
	}
	buf := make([]byte, 65536)
	end := time.Now().Add(d)
	renew := time.Now().Add(meterRenewPeriod)
	packets := 0
	for time.Now().Before(end) && ctx.Err() == nil {
		if time.Now().After(renew) {
			conn.Write(enc.frame(chanMeters, meterRenew(id)))
			renew = time.Now().Add(meterRenewPeriod)
		}
		pc.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		n, _, err := pc.ReadFrom(buf)
		if err != nil {
			continue
		}
		if n < 4+2*words || binary.BigEndian.Uint32(buf) != id {
			continue
		}
		packets++
		off := 4
		for i, s := range strips {
			w := func(k int) float64 { return float64(int16(binary.BigEndian.Uint16(buf[off+2*k:]))) / 256 }
			in, out := math.Max(w(0), w(1)), math.Max(w(2), w(3))
			m := &sums[i]
			m.n++
			m.inPk, m.outPk = math.Max(m.inPk, in), math.Max(m.outPk, out)
			m.inPow += math.Pow(10, in/10)
			m.outPow += math.Pow(10, out/10)
			if meterWords(s) >= 10 {
				if buf[off+16] != 0 || buf[off+17] != 0 {
					m.gateOpen++
				}
				if buf[off+18] != 0 || buf[off+19] != 0 {
					m.dynBusy++
				}
			}
			off += 2 * meterWords(s)
		}
	}
	if packets == 0 {
		return nil, 0, errors.New("the console accepted the meter request but no meter data arrived. A firewall on this computer is the usual cause: allow jamix to receive UDP on private networks, then try again")
	}
	return sums, packets, nil
}

func (s *Server) nativeAddr() (string, error) {
	c, err := s.cons()
	if err != nil {
		return "", err
	}
	host, _, err := net.SplitHostPort(c.addr)
	if err != nil {
		host = c.addr
	}
	p := s.NativePort
	if p == 0 {
		p = nativePort
	}
	return net.JoinHostPort(host, strconv.Itoa(p)), nil
}

// ------------------------------------------------- recordings in progress

// begin marks a recording as being written, so a measure that arrives at
// the same moment waits for it instead of finding no file.
func (s *Server) begin(name string) func() {
	s.mu.Lock()
	if s.writing == nil {
		s.writing = map[string]chan struct{}{}
	}
	ch := make(chan struct{})
	s.writing[name] = ch
	s.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			if s.writing[name] == ch {
				delete(s.writing, name)
			}
			s.mu.Unlock()
			close(ch)
		})
	}
}

func (s *Server) waitFor(ctx context.Context, name string) {
	s.mu.Lock()
	ch := s.writing[name]
	s.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case <-ch:
	case <-ctx.Done():
	}
}
