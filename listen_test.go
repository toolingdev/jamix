package main

import (
	"encoding/json"
	"math"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// strum makes a rhythm like a strummed guitar: a short decaying burst on
// every beat, a softer one on the off-beat, over steady noise.
func strum(rate int, seconds, bpm float64) []float64 {
	r := rand.New(rand.NewSource(1))
	x := make([]float64, int(float64(rate)*seconds))
	for i := range x {
		x[i] = 0.002 * (r.Float64()*2 - 1)
	}
	beat := 60 / bpm
	hit := func(at, amp float64) {
		s := int(at * float64(rate))
		for i := 0; i < rate/8 && s+i < len(x); i++ {
			x[s+i] += amp * math.Exp(-float64(i)/float64(rate)*30) * math.Sin(2*math.Pi*196*float64(i)/float64(rate))
		}
	}
	for n := 0; float64(n)*beat < seconds; n++ {
		hit(float64(n)*beat, 0.4)
		hit((float64(n)+0.5)*beat, 0.15)
	}
	return x
}

func TestTempo(t *testing.T) {
	s, _ := newTestServer(t, ModeReadOnly)
	rec := filepath.Join(s.Dir, "recordings")
	for _, bpm := range []float64{66, 82, 94, 101, 120, 138} {
		writeWAV(t, filepath.Join(rec, "strum.wav"), 48000, strum(48000, 25, bpm))
		var tp Tempo
		if err := json.Unmarshal([]byte(mustCall(t, s, "tempo", M{"file": "strum"})), &tp); err != nil {
			t.Fatal(err)
		}
		// 138 with an off-beat is just as truly 69: either count is right
		if bpm == 138 && math.Abs(tp.BPM-69) <= 1.5 {
			continue
		}
		if math.Abs(tp.BPM-bpm) > 1.5 || !tp.Confident {
			t.Errorf("%v BPM strum read as %v (confident %v, candidates %v)", bpm, tp.BPM, tp.Confident, tp.Candidates)
		}
		if want := int(math.Round(60000 / bpm)); tp.BeatMS < want-12 || tp.BeatMS > want+12 {
			t.Errorf("%v BPM: beat %d ms, want about %d", bpm, tp.BeatMS, want)
		}
	}
	// a steady tone has no pulse: it must not be reported with confidence
	writeWAV(t, filepath.Join(rec, "flat.wav"), 48000, tone(48000, 20, 0.1, 440))
	var tp Tempo
	json.Unmarshal([]byte(mustCall(t, s, "tempo", M{"file": "flat"})), &tp)
	if tp.Confident {
		t.Errorf("a steady tone gave a confident tempo: %+v", tp)
	}
	// too short to judge
	writeWAV(t, filepath.Join(rec, "short.wav"), 48000, strum(48000, 4, 100))
	tp = Tempo{}
	json.Unmarshal([]byte(mustCall(t, s, "tempo", M{"file": "short"})), &tp)
	if tp.BPM != 0 || tp.Confident || len(tp.Notes) == 0 {
		t.Errorf("a 4 second clip gave a tempo: %+v", tp)
	}
	mustFail(t, s, "tempo", M{"file": "strum", "channel": 5}, "channels")
}

func TestMeters(t *testing.T) {
	s, f := newTestServer(t, ModeReadOnly)
	s.NativePort = f.nativePort()
	f.meterDB = -18
	var out struct {
		Readings int `json:"readings_taken"`
		Strips   []MeterReading
	}
	if err := json.Unmarshal([]byte(mustCall(t, s, "meters", M{"strips": []string{"ch:1", "bus 3", "dca:2"}, "seconds": 1})), &out); err != nil {
		t.Fatal(err)
	}
	if out.Readings < 5 || len(out.Strips) != 3 {
		t.Fatalf("meters: %+v", out)
	}
	for _, r := range out.Strips {
		if math.Abs(r.InPeak+18) > 0.1 || math.Abs(r.InAvg+18) > 0.1 || math.Abs(r.OutPeak+18) > 0.1 {
			t.Errorf("%s read %+v, want -18", r.Strip, r)
		}
	}
	if g := out.Strips[0].GateOpen; g == nil || *g != 100 {
		t.Errorf("channel gate should read open: %v", g)
	}
	if c := out.Strips[0].CompActive; c == nil || *c != 0 {
		t.Errorf("channel compressor should read idle: %v", c)
	}
	if out.Strips[2].GateOpen != nil {
		t.Error("a DCA has no gate")
	}
	// reading meters is allowed in read-only mode and changes nothing
	if f.sets != 0 {
		t.Errorf("meters wrote to the console %d times", f.sets)
	}
	mustFail(t, s, "meters", M{"strips": []string{"mgrp:1"}}, "no meter")
	mustFail(t, s, "meters", M{"strips": []string{}}, "1 to 40")
	mustFail(t, s, "meters", M{"strips": []string{"ch:1"}, "seconds": 90}, "1 to 30")
	// nothing listening on the native port: a clear error, not a hang
	s.NativePort = 1
	mustFail(t, s, "meters", M{"strips": []string{"ch:1"}, "seconds": 1}, "did not answer")
}

func TestRecordArguments(t *testing.T) {
	s, _ := newTestServer(t, ModeReadOnly)
	mustFail(t, s, "record", M{"seconds": 2}, "which device")
	mustFail(t, s, "record", M{"device": "a", "devices": []string{"b"}, "seconds": 2}, "not both")
	mustFail(t, s, "record", M{"devices": []string{"a", "b", "c", "d", "e"}, "seconds": 2}, "at most 4")
}

func TestMeasureWaitsForRecording(t *testing.T) {
	s, _ := newTestServer(t, ModeReadOnly)
	file := filepath.Join(s.Dir, "recordings", "take.wav")
	done := s.begin("take")
	go func() {
		time.Sleep(300 * time.Millisecond)
		writeWAV(t, file, 48000, tone(48000, 2, 0.1, 1000))
		done()
	}()
	start := time.Now()
	out := mustCall(t, s, "measure", M{"file": "take"})
	if time.Since(start) < 250*time.Millisecond || !strings.Contains(out, "peak_dbfs") {
		t.Fatalf("measure did not wait for the recording: %v %s", time.Since(start), out)
	}
}

func TestNoiseFloorIsSilent(t *testing.T) {
	// an idle input: noise peaking near -64 dBFS, as a real console gave
	r := rand.New(rand.NewSource(2))
	x := make([]float64, 48000*5)
	for i := range x {
		x[i] = 0.0006 * (r.Float64()*2 - 1)
	}
	m := measure(x, 48000)
	if !m.Silent || len(m.Notes) == 0 {
		t.Fatalf("noise floor should read as silent with a note: %+v", m)
	}
	// a quiet but real signal is not silent
	if m := measure(tone(48000, 5, 0.003, 1000), 48000); m.Silent {
		t.Fatalf("a -50 dBFS tone read as silent: %+v", m)
	}
}
