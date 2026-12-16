package main

// Checks an ffmpeg program against what jamix asks of it. It runs only when
// JAMIX_FFMPEG names one; the release build runs it on Windows and on a Mac
// against the small ffmpeg that goes into the downloads.

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestBundledFFmpeg(t *testing.T) {
	ff := os.Getenv("JAMIX_FFMPEG")
	if ff == "" {
		t.Skip("set JAMIX_FFMPEG to the ffmpeg program to check")
	}
	run := func(args ...string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		out, _ := exec.CommandContext(ctx, ff, args...).CombinedOutput()
		return string(out)
	}

	// 1. It is a build we are allowed to hand out.
	ver := run("-version")
	if !strings.Contains(ver, "ffmpeg version") {
		t.Fatalf("%s did not run: %s", ff, ver)
	}
	for _, bad := range []string{"--enable-gpl", "--enable-nonfree", "--enable-version3"} {
		if strings.Contains(ver, bad) {
			t.Errorf("built with %s; the downloads need a plain LGPL 2.1 build", bad)
		}
	}
	if lic := run("-hide_banner", "-L"); !strings.Contains(lic, "GNU Lesser General Public") {
		t.Errorf("licence text is not the LGPL: %s", lic)
	}

	// 2. It can record from this kind of computer.
	indev := map[string]string{"windows": "dshow", "darwin": "avfoundation", "linux": "alsa"}[runtime.GOOS]
	if indev != "" && !strings.Contains(run("-hide_banner", "-devices"), indev) {
		t.Errorf("no %s input, so it cannot record on %s", indev, runtime.GOOS)
	}
	// jamix's own device listing must run cleanly even with nothing plugged in
	devs, err := listAudioDevices(context.Background(), ff)
	if err != nil && !strings.Contains(err.Error(), "found no audio inputs") {
		t.Errorf("listing devices: %v", err)
	}
	t.Logf("audio inputs seen here: %v", devs)
	// a device that does not exist is an error, not a hang or an empty file
	missing := filepath.Join(t.TempDir(), "missing.wav")
	if err := captureAudio(context.Background(), ff, "jamix no such device", 1, missing); err == nil {
		t.Error("recording from a device that does not exist reported success")
	}

	// 3. It writes what jamix reads: 24-bit WAV from every kind of source a
	// sound card hands over (16-bit, 32-bit, float; 44.1, 48 and 96 kHz;
	// 1 to 48 channels, the WING's USB card being 48).
	type src struct {
		fmt      string
		rate, ch int
	}
	for _, c := range []src{{"s16", 48000, 1}, {"s16", 44100, 2}, {"s32", 48000, 2}, {"flt", 48000, 2}, {"flt", 96000, 2}, {"s32", 48000, 48}, {"s16", 48000, 32}} {
		name := fmt.Sprintf("%s_%d_%dch", c.fmt, c.rate, c.ch)
		graph := fmt.Sprintf("sine=frequency=1000:sample_rate=%d,aformat=sample_fmts=%s", c.rate, c.fmt)
		if c.ch > 1 {
			pan := fmt.Sprintf("pan=%dc", c.ch)
			if c.ch > 2 {
				// a card with many channels has no named layout, only a count
				pan = fmt.Sprintf("pan=%dC", c.ch)
			}
			for i := 0; i < c.ch; i++ {
				pan += fmt.Sprintf("|c%d=c0", i)
			}
			graph += "," + pan
		}
		file := filepath.Join(t.TempDir(), name+".wav")
		args := append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i", graph}, captureOutput(2, file)...)
		if out := run(args...); strings.TrimSpace(out) != "" {
			t.Errorf("%s: ffmpeg said: %s", name, out)
			continue
		}
		w, err := readWAV(file)
		if err != nil {
			t.Errorf("%s: jamix cannot read the recording: %v", name, err)
			continue
		}
		if w.Rate != c.rate || len(w.Channels) != c.ch {
			t.Errorf("%s: got %d Hz, %d channels", name, w.Rate, len(w.Channels))
			continue
		}
		for _, chn := range []int{0, c.ch - 1} {
			m := measure(w.Channels[chn], w.Rate)
			// the test tone is a 1 kHz sine at one eighth of full scale
			if math.Abs(m.PeakDB-(-18.06)) > 0.3 || math.Abs(m.Seconds-2) > 0.1 || m.Silent || m.Clipping {
				t.Errorf("%s channel %d: peak %.2f dBFS, %.2f s, silent=%v clipping=%v", name, chn+1, m.PeakDB, m.Seconds, m.Silent, m.Clipping)
			}
			loud := Band{DB: -999}
			for _, b := range m.Bands {
				if b.DB > loud.DB {
					loud = b
				}
			}
			if loud.Hz != 1000 {
				t.Errorf("%s channel %d: loudest band is %d Hz, want 1000", name, chn+1, loud.Hz)
			}
		}
	}
}

func TestALSADeviceList(t *testing.T) {
	cards := " 0 [PCH            ]: HDA-Intel - HDA Intel PCH\n                      HDA Intel PCH at 0xf7f10000 irq 33\n 1 [WING           ]: USB-Audio - WING\n                      Behringer WING at usb-0000:00:14.0-2, high speed\n"
	pcm := "00-00: ALC892 Analog : ALC892 Analog : playback 1 : capture 1\n00-03: HDMI 0 : HDMI 0 : playback 1\n01-00: USB Audio : USB Audio : playback 1 : capture 1\n"
	got := alsaDevices(cards, pcm)
	want := []string{"default", "plughw:CARD=PCH,DEV=0", "plughw:CARD=WING,DEV=0"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i, w := range want {
		if got[i].Name != w {
			t.Fatalf("device %d: got %q, want %q", i, got[i].Name, w)
		}
	}
	if got[2].Kind != "WING" {
		t.Fatalf("card name: %q", got[2].Kind)
	}
	if d := alsaDevices("", ""); len(d) != 1 {
		t.Fatalf("no cards: %v", d)
	}
}
