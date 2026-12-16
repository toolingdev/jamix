package main

// Console is jamix's view of one WING: read a setting, change one and read
// it back, list what a node holds, and walk the whole tree. Everything goes
// over OSC (UDP 2223); the console never echoes a change, so every write is
// followed by a read.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	oscPort       = 2223
	discoveryPort = 2222
	faderOff      = -144.0 // the console's "-oo"
)

func trimFloat(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// stripRef is one strip: Kind is ch, aux, bus, main, mtx, dca or mgrp; N is 1-based.
type stripRef struct {
	Kind string
	N    int
}

func (s stripRef) Path() string { return "/" + s.Kind + "/" + strconv.Itoa(s.N) }

var kindOrder = []string{"ch", "aux", "bus", "main", "mtx", "dca", "mgrp"}
var kindCount = map[string]int{"ch": 40, "aux": 8, "bus": 16, "main": 4, "mtx": 8, "dca": 16, "mgrp": 8}

func allStrips() []stripRef {
	var out []stripRef
	for _, k := range kindOrder {
		for n := 1; n <= kindCount[k]; n++ {
			out = append(out, stripRef{k, n})
		}
	}
	return out
}

// parseStrip reads "ch:3", "ch3", "CH 3", "/ch/3", "bus 12".
func parseStrip(s string) (stripRef, error) {
	t := strings.ToLower(strings.TrimSpace(s))
	t = strings.NewReplacer("/", " ", ":", " ", "-", " ", "channel", "ch", "matrix", "mtx", "mutegroup", "mgrp").Replace(t)
	t = strings.Join(strings.Fields(t), "")
	i := strings.IndexAny(t, "0123456789")
	if i <= 0 {
		return stripRef{}, fmt.Errorf("%q is not a strip (say ch:3, bus:12, main:2, mtx:1, dca:4 or mgrp:8)", s)
	}
	n, err := strconv.Atoi(t[i:])
	kind := t[:i]
	if err != nil || kindCount[kind] == 0 || n < 1 || n > kindCount[kind] {
		return stripRef{}, fmt.Errorf("%q is not a strip (say ch:3, bus:12, main:2, mtx:1, dca:4 or mgrp:8)", s)
	}
	return stripRef{kind, n}, nil
}

// identity is what a console says about itself.
type identity struct {
	IP       string `json:"ip"`
	Name     string `json:"name"`
	Model    string `json:"model"`
	Serial   string `json:"serial"`
	Firmware string `json:"firmware"`
}

func parseIdentity(s string) (identity, bool) {
	p := strings.Split(strings.TrimRight(s, "\x00\r\n "), ",")
	if len(p) < 6 || !strings.EqualFold(p[0], "WING") {
		return identity{}, false
	}
	return identity{IP: p[1], Name: p[2], Model: p[3], Serial: p[4], Firmware: strings.Join(p[5:], ",")}, true
}

// discoverTargets are where "WING?" goes: the limited broadcast and each
// IPv4 interface's own broadcast address.
func discoverTargets() []string {
	out := []string{net.JoinHostPort("255.255.255.255", strconv.Itoa(discoveryPort))}
	ifs, _ := net.Interfaces()
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagBroadcast == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip, mask := n.IP.To4(), net.IP(n.Mask).To4()
			if ip == nil || len(mask) != 4 {
				continue
			}
			b := make(net.IP, 4)
			for i := range b {
				b[i] = ip[i] | ^mask[i]
			}
			out = append(out, net.JoinHostPort(b.String(), strconv.Itoa(discoveryPort)))
		}
	}
	return out
}

// discover asks every target and collects answers until timeout.
func discover(targets []string, timeout time.Duration) []identity {
	pc, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return nil
	}
	defer pc.Close()
	for _, t := range targets {
		if ua, err := net.ResolveUDPAddr("udp4", t); err == nil {
			pc.WriteTo([]byte("WING?"), ua)
		}
	}
	pc.SetReadDeadline(time.Now().Add(timeout))
	seen := map[string]identity{}
	buf := make([]byte, 1024)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			break
		}
		id, ok := parseIdentity(string(buf[:n]))
		if !ok {
			continue
		}
		if id.IP == "" || id.IP == "0.0.0.0" {
			if ua, ok := from.(*net.UDPAddr); ok {
				id.IP = ua.IP.String()
			}
		}
		seen[id.IP] = id
	}
	out := make([]identity, 0, len(seen))
	for _, id := range seen {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IP < out[j].IP })
	return out
}

// Leaf is one setting in the console's tree.
type Leaf struct {
	Path     string   `json:"path"`
	Type     string   `json:"type"` // number, fader, int, choice, text
	ReadOnly bool     `json:"read_only,omitempty"`
	Min      float64  `json:"min,omitempty"`
	Max      float64  `json:"max,omitempty"`
	Choices  []string `json:"choices,omitempty"`
	Long     string   `json:"long_name,omitempty"`
	Node     bool     `json:"has_children,omitempty"`
}

func leafOf(path string, d nodeDef) Leaf {
	l := Leaf{Path: path, ReadOnly: d.ReadOnly(), Long: d.Long}
	switch d.Type() {
	case typeNode:
		l.Node, l.Type = true, "node"
	case typeLinF, typeLogF:
		l.Type, l.Min, l.Max = "number", d.Min, d.Max
	case typeFader:
		l.Type, l.Min, l.Max = "fader", faderOff, 10
	case typeInt:
		l.Type, l.Min, l.Max = "int", d.Min, d.Max
	case typeEnum, typeFEnum:
		l.Type, l.Choices = "choice", d.Items
	default:
		l.Type = "text"
	}
	return l
}

type Console struct {
	addr string
	osc  *oscClient

	mu     sync.Mutex
	leaves []Leaf // cached walk
}

// OpenConsole takes "192.168.1.50" or "host:port".
func OpenConsole(addr string) (*Console, error) {
	if addr == "" {
		return nil, errors.New("no console address: run jamix setup once, or use the discover tool to find one")
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, strconv.Itoa(oscPort))
	}
	o, err := dialOSC(addr)
	if err != nil {
		return nil, err
	}
	return &Console{addr: addr, osc: o}, nil
}

func (c *Console) Close() { c.osc.Close() }

// Hello reads /? (the console's identity). It proves the console answers.
func (c *Console) Hello(ctx context.Context) (identity, error) {
	r, err := c.osc.raw(ctx, "/?")
	if err != nil {
		// A real WING (fw 3.1.2) answers /? on the address it also uses for
		// errors ("/*"), so the identity arrives looking like an error text.
		var ce consoleError
		if errors.As(err, &ce) {
			if id, ok := parseIdentity(strings.SplitN(string(ce), "; ", 2)[0]); ok {
				return id, nil
			}
		}
		if errors.Is(err, errNoAnswer) {
			return identity{}, fmt.Errorf("no console answered at %s (is it on, on this network, and is the address right?)", c.addr)
		}
		return identity{}, err
	}
	id, ok := parseIdentity(firstString(r.vals))
	if !ok {
		return identity{}, fmt.Errorf("something answered at %s, but not as a WING (%q)", c.addr, firstString(r.vals))
	}
	return id, nil
}

func checkPath(path string) error {
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, " \t\n*?#,") || strings.HasSuffix(path, "/") && path != "/" {
		return fmt.Errorf("%q is not a console path (they look like /ch/1/fdr)", path)
	}
	return nil
}

func (c *Console) Get(ctx context.Context, path string) (value, error) {
	if err := checkPath(path); err != nil {
		return value{}, err
	}
	v, err := c.osc.get(ctx, path)
	if err != nil {
		return v, fmt.Errorf("%s: %w", path, err)
	}
	return v, nil
}

// Children lists what a node holds.
func (c *Console) Children(ctx context.Context, path string) ([]Leaf, error) {
	if err := checkPath(path); err != nil {
		return nil, err
	}
	var ds []nodeDef
	var err error
	for try := 0; try < 3; try++ {
		if ds, err = c.osc.dd(ctx, path); err == nil {
			break
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	out := make([]Leaf, 0, len(ds))
	for _, d := range ds {
		name := d.Name
		if name == "" {
			name = strconv.Itoa(d.Index)
		}
		cp := strings.TrimSuffix(path, "/") + "/" + name
		out = append(out, leafOf(cp, d))
	}
	return out, nil
}

// Walk returns every setting on the console (cached after the first call).
func (c *Console) Walk(ctx context.Context) ([]Leaf, error) {
	c.mu.Lock()
	if c.leaves != nil {
		defer c.mu.Unlock()
		return c.leaves, nil
	}
	c.mu.Unlock()

	var mu sync.Mutex
	var wg sync.WaitGroup
	var out []Leaf
	var firstErr error
	sem := make(chan struct{}, 8)
	var visit func(p string)
	visit = func(p string) {
		defer wg.Done()
		sem <- struct{}{}
		kids, err := c.Children(ctx, p)
		<-sem
		if err != nil {
			mu.Lock()
			if firstErr == nil {
				firstErr = err
			}
			mu.Unlock()
			return
		}
		for _, k := range kids {
			if k.Path == p { // a leaf asked about itself
				continue
			}
			if k.Node {
				wg.Add(1)
				go visit(k.Path)
				continue
			}
			mu.Lock()
			out = append(out, k)
			mu.Unlock()
		}
	}
	wg.Add(1)
	go visit("/")
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	c.mu.Lock()
	c.leaves = out
	c.mu.Unlock()
	return out, nil
}

// oscArg turns what the caller wants into the argument the console expects
// for a setting whose current value is before.
func oscArg(before value, want any) (any, float64, string, error) {
	num := func() (float64, error) {
		switch x := want.(type) {
		case float64:
			return x, nil
		case int:
			return float64(x), nil
		case bool:
			if x {
				return 1, nil
			}
			return 0, nil
		case string:
			t := strings.ToLower(strings.TrimSpace(x))
			switch t {
			case "-oo", "-inf", "off":
				return faderOff, nil
			case "true", "on":
				return 1, nil
			case "false":
				return 0, nil
			}
			f, err := strconv.ParseFloat(t, 64)
			if err != nil {
				return 0, fmt.Errorf("%q is not a number", x)
			}
			return f, nil
		}
		return 0, fmt.Errorf("value %v is not a number", want)
	}
	switch before.kind {
	case 'i':
		f, err := num()
		if err != nil {
			return nil, 0, "", err
		}
		if f != math.Trunc(f) {
			return nil, 0, "", fmt.Errorf("this setting takes whole numbers, not %v", want)
		}
		return int32(f), f, "", nil
	case 'f':
		f, err := num()
		if err != nil {
			return nil, 0, "", err
		}
		return float32(f), f, "", nil
	}
	switch x := want.(type) {
	case string:
		return x, 0, x, nil
	case float64:
		s := trimFloat(x)
		return s, 0, s, nil
	case bool:
		if x {
			return "1", 0, "1", nil
		}
		return "0", 0, "0", nil
	}
	return nil, 0, "", fmt.Errorf("value %v is not text", want)
}

// took says whether after is what was asked for. The console rounds to its
// own steps (420 Hz becomes 421), so numbers get a small tolerance.
func took(after value, wantNum float64, wantText string) bool {
	switch after.kind {
	case 'i':
		return after.f == wantNum
	case 'f':
		tol := math.Max(0.11, math.Abs(wantNum)*0.03)
		return math.Abs(after.f-wantNum) <= tol
	}
	return strings.EqualFold(strings.TrimSpace(after.s), strings.TrimSpace(wantText))
}

// Write changes one setting and reads it back. It returns the value before
// and after; err is set when the console did not end up where asked.
func (c *Console) Write(ctx context.Context, path string, want any) (before, after value, err error) {
	if before, err = c.Get(ctx, path); err != nil {
		return
	}
	arg, wantNum, wantText, err := oscArg(before, want)
	if err != nil {
		return before, before, fmt.Errorf("%s: %w", path, err)
	}
	mark := c.osc.errMark()
	if err = c.osc.set(path, arg); err != nil {
		return before, before, err
	}
	for try := 0; try < 4; try++ {
		select {
		case <-time.After(time.Duration(40+60*try) * time.Millisecond):
		case <-ctx.Done():
			return before, before, ctx.Err()
		}
		if after, err = c.Get(ctx, path); err != nil {
			continue
		}
		if took(after, wantNum, wantText) {
			return before, after, nil
		}
	}
	if err != nil {
		return before, after, fmt.Errorf("%s: changed, but the read-back failed: %w", path, err)
	}
	if e := c.osc.errSince(mark); e != "" {
		return before, after, fmt.Errorf("%s: the console refused the change (%s); it still reads %s", path, e, after.s)
	}
	return before, after, fmt.Errorf("%s: asked for %v but the console reads %s (it may be locked, read-only, or out of range)", path, want, after.s)
}

// triggerPath: "$action" settings start something (recall, record, play)
// and then fall back to idle, so they cannot be checked by reading back.
func triggerPath(path string) bool { return strings.HasSuffix(path, "/$action") }

// Trigger sends an action and reports an error only if the console
// answered with one.
func (c *Console) Trigger(ctx context.Context, path string, want any) (value, error) {
	before, err := c.Get(ctx, path)
	if err != nil {
		return before, err
	}
	arg, _, _, err := oscArg(before, want)
	if err != nil {
		return before, fmt.Errorf("%s: %w", path, err)
	}
	mark := c.osc.errMark()
	if err = c.osc.set(path, arg); err != nil {
		return before, err
	}
	select {
	case <-time.After(150 * time.Millisecond):
	case <-ctx.Done():
		return before, ctx.Err()
	}
	if e := c.osc.errSince(mark); e != "" {
		return before, fmt.Errorf("%s: the console refused it (%s)", path, e)
	}
	after, err := c.Get(ctx, path)
	if err != nil {
		return before, nil
	}
	return after, nil
}
