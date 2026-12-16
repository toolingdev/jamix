package main

// The snapshot builder writes a WING snapshot file (.snap, JSON) from a
// console copy: it takes a snapshot saved from the user's own console as the
// frame, replaces every mix value with the one in the copy, then applies a
// list of extra changes. It only writes a file. Loading it is done by a
// person, at the console or in WING Edit.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
)

// obj is a JSON object that keeps its key order, so the file comes out in
// the same order the console wrote it.
type obj struct {
	keys []string
	vals map[string]any
}

func parseOrdered(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	v, err := readValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("extra data after the JSON value")
	}
	return v, nil
}

func readValue(dec *json.Decoder) (any, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	d, ok := t.(json.Delim)
	if !ok {
		return t, nil
	}
	switch d {
	case '{':
		o := &obj{vals: map[string]any{}}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return nil, err
			}
			k := kt.(string)
			v, err := readValue(dec)
			if err != nil {
				return nil, err
			}
			if _, dup := o.vals[k]; !dup {
				o.keys = append(o.keys, k)
			}
			o.vals[k] = v
		}
		_, err := dec.Token()
		return o, err
	case '[':
		var arr []any
		for dec.More() {
			v, err := readValue(dec)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		_, err := dec.Token()
		return arr, err
	}
	return nil, fmt.Errorf("unexpected %v", d)
}

func writeOrdered(buf *bytes.Buffer, v any) {
	switch x := v.(type) {
	case *obj:
		buf.WriteByte('{')
		for i, k := range x.keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			buf.Write(kb)
			buf.WriteByte(':')
			writeOrdered(buf, x.vals[k])
		}
		buf.WriteByte('}')
	case []any:
		buf.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			writeOrdered(buf, e)
		}
		buf.WriteByte(']')
	case json.Number:
		buf.WriteString(x.String())
	default:
		b, _ := json.Marshal(x)
		buf.Write(b)
	}
}

// walkLeaves calls fn for every non-object value under o.
func walkLeaves(o *obj, prefix string, fn func(path string, parent *obj, key string)) {
	for _, k := range o.keys {
		p := prefix + "/" + k
		if child, ok := o.vals[k].(*obj); ok {
			walkLeaves(child, p, fn)
		} else {
			fn(p, o, k)
		}
	}
}

func numText(f float64) json.Number {
	if f == math.Trunc(f) && math.Abs(f) < 1e9 {
		return json.Number(strconv.FormatInt(int64(f), 10))
	}
	return json.Number(strconv.FormatFloat(f, 'g', -1, 32))
}

// snapValue is the value to store for a setting, given what the frame
// holds there now (which fixes the JSON type) and what the copy says.
// keep is true when the frame already holds the same value.
func snapValue(old any, v Val) (out any, keep bool, err error) {
	switch o := old.(type) {
	case bool:
		on := v.Text == "1" || strings.EqualFold(v.Text, "true") || strings.EqualFold(v.Text, "on")
		if v.Num != nil {
			on = *v.Num != 0
		}
		return on, on == o, nil
	case json.Number:
		var f float64
		if v.Num != nil {
			f = *v.Num
		} else if g, e := strconv.ParseFloat(strings.TrimSpace(v.Text), 64); e == nil {
			f = g
		} else {
			return nil, false, fmt.Errorf("the copy holds %q where the snapshot has a number", v.Text)
		}
		of, _ := o.Float64()
		if float32(of) == float32(f) {
			return o, true, nil
		}
		return numText(f), false, nil
	case string:
		return v.Text, v.Text == o, nil
	}
	return old, true, nil // null, arrays: left alone
}

// userValue converts a change the caller listed into the frame's JSON type.
func userValue(old any, want any) (any, error) {
	switch old.(type) {
	case bool:
		switch x := want.(type) {
		case bool:
			return x, nil
		case float64:
			return x != 0, nil
		case string:
			return x == "1" || strings.EqualFold(x, "true") || strings.EqualFold(x, "on"), nil
		}
	case json.Number:
		switch x := want.(type) {
		case float64:
			return numText(x), nil
		case bool:
			if x {
				return json.Number("1"), nil
			}
			return json.Number("0"), nil
		case string:
			if strings.TrimSpace(x) == "-oo" {
				return numText(faderOff), nil
			}
			if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil {
				return numText(f), nil
			}
		}
	case string:
		switch x := want.(type) {
		case string:
			return x, nil
		case float64:
			return trimFloat(x), nil
		}
	}
	return nil, fmt.Errorf("value %v does not fit (the snapshot holds %v there)", want, old)
}

type SnapshotReport struct {
	File         string   `json:"file"`
	Settings     int      `json:"settings_in_snapshot"`
	FromCopy     int      `json:"values_taken_from_copy"`
	SameAsFrame  int      `json:"values_same_as_frame"`
	Changes      int      `json:"extra_changes_applied"`
	KeptNoValue  int      `json:"kept_from_frame_not_in_copy"`
	KeptPrefixes []string `json:"kept_from_frame_on_request,omitempty"`
	KeptModels   []string `json:"kept_from_frame_processor_model_differs,omitempty"`
	Problems     []string `json:"problems,omitempty"`
	Verified     bool     `json:"verified"`
	Note         string   `json:"note"`
	bytes        []byte
}

type PathValue struct {
	Path  string `json:"path"`
	Value any    `json:"value"`
}

// BuildSnapshot returns the new snapshot's bytes and a report.
func BuildSnapshot(frame []byte, d *Dump, changes []PathValue, keep []string) (*SnapshotReport, error) {
	root, err := parseOrdered(frame)
	if err != nil {
		return nil, fmt.Errorf("the frame snapshot is not valid JSON: %w", err)
	}
	top, ok := root.(*obj)
	if !ok {
		return nil, errors.New("the frame is not a WING snapshot")
	}
	ae, ok := top.vals["ae_data"].(*obj)
	if t, _ := top.vals["type"].(string); !ok || !strings.HasPrefix(t, "snapshot") {
		return nil, errors.New("the frame is not a WING snapshot (it needs \"type\": \"snapshot…\" and \"ae_data\"); save one from your console or WING Edit first")
	}
	rep := &SnapshotReport{KeptPrefixes: keep}

	// A processor whose model differs from the frame stores different
	// settings under the same names, so that whole block keeps the frame's
	// model and settings.
	var otherModel []string
	walkLeaves(ae, "", func(path string, parent *obj, key string) {
		if key != "mdl" {
			return
		}
		if v, ok := d.Values[path]; ok {
			if s, _ := parent.vals[key].(string); s != v.Text {
				otherModel = append(otherModel, strings.TrimSuffix(path, "mdl"))
			}
		}
	})
	sort.Strings(otherModel)
	rep.KeptModels = otherModel
	skip := func(path string) bool {
		for _, p := range keep {
			if strings.HasPrefix(path, p) {
				return true
			}
		}
		for _, p := range otherModel {
			if strings.HasPrefix(path, p) {
				return true
			}
		}
		return false
	}

	expect := map[string]any{}
	walkLeaves(ae, "", func(path string, parent *obj, key string) {
		rep.Settings++
		expect[path] = parent.vals[key]
		if skip(path) {
			return
		}
		v, ok := d.Values[path]
		if !ok {
			rep.KeptNoValue++
			return
		}
		nv, same, err := snapValue(parent.vals[key], v)
		if err != nil {
			rep.Problems = append(rep.Problems, path+": "+err.Error())
			return
		}
		if same {
			rep.SameAsFrame++
			return
		}
		rep.FromCopy++
		parent.vals[key] = nv
		expect[path] = nv
	})

	for _, c := range changes {
		node := ae
		keys := strings.Split(strings.Trim(c.Path, "/"), "/")
		for _, k := range keys[:len(keys)-1] {
			next, ok := node.vals[k].(*obj)
			if !ok {
				node = nil
				break
			}
			node = next
		}
		last := keys[len(keys)-1]
		if node == nil {
			return nil, fmt.Errorf("change %s: no such setting in the snapshot", c.Path)
		}
		old, ok := node.vals[last]
		if _, isObj := old.(*obj); !ok || isObj {
			return nil, fmt.Errorf("change %s: no such setting in the snapshot", c.Path)
		}
		nv, err := userValue(old, c.Value)
		if err != nil {
			return nil, fmt.Errorf("change %s: %w", c.Path, err)
		}
		node.vals[last] = nv
		expect[c.Path] = nv
		rep.Changes++
	}

	var buf bytes.Buffer
	writeOrdered(&buf, top)
	rep.bytes = buf.Bytes()

	// Check: read the result back; every setting must hold what was meant,
	// and everything outside ae_data must be untouched.
	back, err := parseOrdered(rep.bytes)
	if err != nil {
		return nil, fmt.Errorf("the built snapshot does not read back: %w", err)
	}
	orig, _ := parseOrdered(frame)
	bt, ot := back.(*obj), orig.(*obj)
	rep.Verified = true
	for _, k := range ot.keys {
		if k == "ae_data" {
			continue
		}
		var a, b bytes.Buffer
		writeOrdered(&a, ot.vals[k])
		writeOrdered(&b, bt.vals[k])
		if !bytes.Equal(a.Bytes(), b.Bytes()) {
			rep.Verified = false
			rep.Problems = append(rep.Problems, k+" changed but should not have")
		}
	}
	n := 0
	walkLeaves(bt.vals["ae_data"].(*obj), "", func(path string, parent *obj, key string) {
		n++
		var a, b bytes.Buffer
		writeOrdered(&a, expect[path])
		writeOrdered(&b, parent.vals[key])
		if !bytes.Equal(a.Bytes(), b.Bytes()) {
			rep.Verified = false
			rep.Problems = append(rep.Problems, path+" did not come out as meant")
		}
	})
	if n != rep.Settings {
		rep.Verified = false
		rep.Problems = append(rep.Problems, "the number of settings changed")
	}
	rep.Note = "This file has not been loaded on the console. Load it yourself, the first time in an empty room: a snapshot recalls mutes and every fader."
	return rep, nil
}
