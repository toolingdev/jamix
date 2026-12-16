package main

// A dump is a copy of every setting on the console at one moment, kept as a
// JSON file. Dumps are what diff, apply and the snapshot builder work from.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// Val is one setting's value: the console's own display text, and the
// number behind it when there is one.
type Val struct {
	Text string   `json:"text"`
	Num  *float64 `json:"num,omitempty"`
}

func valOf(v value) Val {
	out := Val{Text: v.s}
	if v.kind == 'i' || v.kind == 'f' {
		f := v.f
		out.Num = &f
	}
	return out
}

type Dump struct {
	Console identity       `json:"console"`
	Taken   time.Time      `json:"taken"`
	Note    string         `json:"note,omitempty"`
	Failed  []string       `json:"unreadable,omitempty"`
	Values  map[string]Val `json:"values"`
}

// runtimePath: "$" settings are the console's live status and controls
// (meters, transport, scene recall), not part of a mix.
func runtimePath(path string) bool { return strings.Contains(path, "/$") }

// TakeDump reads every setting. Status ("$") settings are left out.
func (c *Console) TakeDump(ctx context.Context, note string) (*Dump, error) {
	id, err := c.Hello(ctx)
	if err != nil {
		return nil, err
	}
	leaves, err := c.Walk(ctx)
	if err != nil {
		return nil, err
	}
	d := &Dump{Console: id, Taken: time.Now().UTC().Truncate(time.Second), Note: note, Values: make(map[string]Val, len(leaves))}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	for _, l := range leaves {
		if runtimePath(l.Path) {
			continue
		}
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			var v value
			var err error
			for try := 0; try < 3; try++ {
				if v, err = c.osc.get(ctx, p); err == nil {
					break
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				d.Failed = append(d.Failed, p)
				return
			}
			d.Values[p] = valOf(v)
		}(l.Path)
	}
	wg.Wait()
	sort.Strings(d.Failed)
	if len(d.Values) == 0 {
		return nil, fmt.Errorf("the console answered but no setting could be read")
	}
	return d, nil
}

func (d *Dump) Save(file string) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return os.WriteFile(file, b, 0o644)
}

func LoadDump(file string) (*Dump, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var d Dump
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("%s is not a jamix console copy: %w", file, err)
	}
	if len(d.Values) == 0 {
		return nil, fmt.Errorf("%s holds no settings", file)
	}
	return &d, nil
}

// Change is one difference between two dumps.
type Change struct {
	Path string `json:"path"`
	A    string `json:"a"`
	B    string `json:"b"`
}

// DiffDumps lists settings whose display text differs, optionally only
// under a path prefix. Settings present on one side only are listed with
// "(missing)".
func DiffDumps(a, b *Dump, prefix string) []Change {
	var out []Change
	for p, va := range a.Values {
		if prefix != "" && !strings.HasPrefix(p, prefix) {
			continue
		}
		vb, ok := b.Values[p]
		if !ok {
			out = append(out, Change{p, va.Text, "(missing)"})
		} else if va.Text != vb.Text {
			out = append(out, Change{p, va.Text, vb.Text})
		}
	}
	for p, vb := range b.Values {
		if prefix != "" && !strings.HasPrefix(p, prefix) {
			continue
		}
		if _, ok := a.Values[p]; !ok {
			out = append(out, Change{p, "(missing)", vb.Text})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}
