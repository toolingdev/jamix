package main

// A small MCP server over stdio: newline-delimited JSON-RPC 2.0 with
// initialize, ping, tools/list and tools/call. No dependencies.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
)

const version = "0.1.1"

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
	run         func(ctx context.Context, args json.RawMessage) (any, error)
}

var protocolVersions = map[string]bool{"2024-11-05": true, "2025-03-26": true, "2025-06-18": true}

// serve reads requests from in and writes responses to out until in closes.
func (s *Server) serve(ctx context.Context, in io.Reader, out io.Writer) error {
	var wmu sync.Mutex
	send := func(r rpcResponse) {
		r.JSONRPC = "2.0"
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.Encode(r) // ends with a newline
		wmu.Lock()
		out.Write(buf.Bytes())
		wmu.Unlock()
	}
	tools := s.tools()
	byName := map[string]*tool{}
	for i := range tools {
		byName[tools[i].Name] = &tools[i]
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	var wg sync.WaitGroup
	defer wg.Wait()
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			send(rpcResponse{ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}})
			continue
		}
		if req.ID == nil { // a notification: nothing to answer
			continue
		}
		switch req.Method {
		case "initialize":
			var p struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			json.Unmarshal(req.Params, &p)
			pv := "2025-06-18"
			if protocolVersions[p.ProtocolVersion] {
				pv = p.ProtocolVersion
			}
			send(rpcResponse{ID: req.ID, Result: map[string]any{
				"protocolVersion": pv,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "jamix", "version": version},
				"instructions":    s.instructions(),
			}})
		case "ping":
			send(rpcResponse{ID: req.ID, Result: map[string]any{}})
		case "tools/list":
			send(rpcResponse{ID: req.ID, Result: map[string]any{"tools": tools}})
		case "tools/call":
			var p struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if err := json.Unmarshal(req.Params, &p); err != nil {
				send(rpcResponse{ID: req.ID, Error: &rpcError{-32602, "bad params"}})
				continue
			}
			t := byName[p.Name]
			if t == nil {
				send(rpcResponse{ID: req.ID, Error: &rpcError{-32602, "unknown tool: " + p.Name}})
				continue
			}
			if len(p.Arguments) == 0 {
				p.Arguments = json.RawMessage("{}")
			}
			wg.Add(1)
			go func(id json.RawMessage) {
				defer wg.Done()
				send(rpcResponse{ID: id, Result: callResult(t, ctx, p.Arguments)})
			}(req.ID)
		default:
			send(rpcResponse{ID: req.ID, Error: &rpcError{-32601, "method not found: " + req.Method}})
		}
	}
	return sc.Err()
}

func callResult(t *tool, ctx context.Context, args json.RawMessage) (res map[string]any) {
	text := func(s string, isErr bool) map[string]any {
		return map[string]any{"content": []map[string]any{{"type": "text", "text": s}}, "isError": isErr}
	}
	defer func() {
		if r := recover(); r != nil {
			res = text(fmt.Sprintf("jamix hit an internal error in %s: %v", t.Name, r), true)
		}
	}()
	out, err := t.run(ctx, args)
	if err != nil {
		return text(err.Error(), true)
	}
	if s, ok := out.(string); ok {
		return text(s, false)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(out); err != nil {
		return text(err.Error(), true)
	}
	return text(strings.TrimSpace(buf.String()), false)
}

// schema helpers
func object(required []string, props map[string]any) map[string]any {
	m := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func num(desc string) map[string]any { return map[string]any{"type": "number", "description": desc} }
func boolean(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}
func anyValue(desc string) map[string]any {
	return map[string]any{"type": []string{"number", "string", "boolean"}, "description": desc}
}
func list(items map[string]any, desc string) map[string]any {
	return map[string]any{"type": "array", "items": items, "description": desc}
}
