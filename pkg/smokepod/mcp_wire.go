package smokepod

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
)

const (
	mcpVersion = "2025-11-25"
	maxFrame   = 1 << 20
	maxPages   = 32
	maxTools   = 512
)

type MCPExchange struct {
	Method    string    `json:"method"`
	Tool      string    `json:"tool,omitempty"`
	ID        int64     `json:"id"`
	Request   *Evidence `json:"request,omitempty"`
	Reply     *Evidence `json:"reply,omitempty"`
	Kind      string    `json:"kind,omitempty"`
	ErrorCode *int64    `json:"errorCode,omitempty"`
}

type MCPLaunch struct {
	Launch
	Exit          *int          `json:"exit,omitempty"`
	Signal        string        `json:"signal,omitempty"`
	Stderr        *Evidence     `json:"stderr,omitempty"`
	Protocol      string        `json:"protocol,omitempty"`
	Server        string        `json:"server,omitempty"`
	Version       string        `json:"version,omitempty"`
	Tools         []string      `json:"tools"`
	Exchanges     []MCPExchange `json:"exchanges"`
	Initialized   *Evidence     `json:"initialized,omitempty"`
	Pings         int           `json:"pings"`
	Notifications int           `json:"notifications"`
}

type mcpWire struct {
	ctx    context.Context
	in     io.Writer
	out    *bufio.Reader
	log    *MCPLaunch
	sent   int
	frames int
}

// Keep IDs unpredictable so a queued unsolicited response cannot satisfy
// a subsequent request. Use the integer range shared by JSON peers.
func requestID() int64 {
	var b [8]byte
	rand.Read(b[:])
	return int64(binary.BigEndian.Uint64(b[:]) & ((1 << 53) - 1))
}

func (m *mcpWire) send(msg map[string]any) (*Evidence, error) {
	if err := context.Cause(m.ctx); err != nil {
		return nil, err
	}
	msg["jsonrpc"] = "2.0"
	data, err := json.Marshal(msg, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	m.sent += len(data) + 1
	if len(data) > maxFrame || m.sent > maxStreamBytes {
		return nil, fmt.Errorf("MCP request byte limit exceeded")
	}
	if _, err = m.in.Write(append(data, '\n')); err != nil {
		return nil, fmt.Errorf("MCP stdin: %w", err)
	}
	ev := evidence("json", data)
	return &ev, nil
}

func decodeFrame(line []byte) (map[string]any, error) {
	if len(line) > maxFrame {
		return nil, fmt.Errorf("MCP frame byte limit exceeded")
	}
	d := jsontext.NewDecoder(bytes.NewReader(line))
	for n := 0; ; n++ {
		_, err := d.ReadToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("MCP frame: %w", err)
		}
		if d.StackDepth() > 32 || n >= maxSuiteTokens {
			return nil, fmt.Errorf("MCP frame exceeds token or nesting limit")
		}
	}
	var msg map[string]any
	if err := json.Unmarshal(line, &msg, exactNumbers); err != nil {
		return nil, fmt.Errorf("MCP frame: %w", err)
	}
	if msg["jsonrpc"] != "2.0" {
		return nil, fmt.Errorf("invalid JSON-RPC version")
	}
	return msg, nil
}

func rpcInteger(v any) (int64, bool) {
	n, ok := v.(jsontext.Value)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(string(n), 10, 64)
	return i, err == nil
}

func (m *mcpWire) receive(pending *MCPExchange) (map[string]any, error) {
	for {
		if err := context.Cause(m.ctx); err != nil {
			return nil, err
		}
		line, err := m.out.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			return nil, fmt.Errorf("MCP frame byte limit exceeded")
		}
		if err == io.EOF && len(line) == 0 && pending == nil {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("missing or incomplete MCP frame: %w", err)
		}
		m.frames++
		if m.frames > 256 {
			return nil, fmt.Errorf("MCP frame count exceeded")
		}
		line = line[:len(line)-1]
		msg, err := decodeFrame(line)
		if err != nil {
			return nil, err
		}
		id, hasID := msg["id"]
		_, result := msg["result"]
		_, failure := msg["error"]
		params, hasParams := msg["params"]
		if method, present := msg["method"]; present {
			name, _ := method.(string)
			_, object := params.(map[string]any)
			if result || failure || name == "" || hasParams && !object {
				return nil, fmt.Errorf("malformed server message")
			}
			if !hasID {
				if name == "ping" {
					return nil, fmt.Errorf("ping requires a request ID")
				}
				m.log.Notifications++
				continue
			}
			_, number := rpcInteger(id)
			_, str := id.(string)
			if name != "ping" || !number && !str {
				return nil, fmt.Errorf("unsupported server request or ID")
			}
			if _, err := m.send(map[string]any{"id": id, "result": map[string]any{}}); err != nil {
				return nil, err
			}
			m.log.Pings++
			continue
		}
		if pending == nil {
			return nil, fmt.Errorf("unsolicited MCP reply")
		}
		value, ok := rpcInteger(id)
		if !ok || value != pending.ID || result == failure || hasParams {
			return nil, fmt.Errorf("invalid JSON-RPC envelope or response ID")
		}
		ev := evidence("json", line)
		pending.Reply = &ev
		if failure {
			obj, _ := msg["error"].(map[string]any)
			code, number := rpcInteger(obj["code"])
			_, message := obj["message"].(string)
			if !number || !message {
				return nil, fmt.Errorf("invalid JSON-RPC error")
			}
			pending.Kind = "error"
			pending.ErrorCode = &code
			return nil, nil
		}
		obj, ok := msg["result"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("expected a result object")
		}
		if pending.Method == "tools/call" {
			if err := validateToolResult(obj); err != nil {
				return nil, err
			}
			if obj["isError"] == true {
				pending.Kind = "toolError"
				return obj, nil
			}
		}
		pending.Kind = "result"
		return obj, nil
	}
}

func (m *mcpWire) exchange(method string, params map[string]any) (map[string]any, error) {
	tool, _ := params["name"].(string)
	id := requestID()
	for slices.ContainsFunc(m.log.Exchanges, func(x MCPExchange) bool { return x.ID == id }) {
		id = requestID()
	}
	m.log.Exchanges = append(m.log.Exchanges, MCPExchange{ID: id, Method: method, Tool: tool})
	x := &m.log.Exchanges[len(m.log.Exchanges)-1]
	var err error
	x.Request, err = m.send(map[string]any{"method": method, "params": params, "id": x.ID})
	if err != nil {
		return nil, err
	}
	result, err := m.receive(x)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	if x.ErrorCode != nil && method != "tools/call" {
		return nil, fmt.Errorf("%s returned JSON-RPC error %d", method, *x.ErrorCode)
	}
	return result, nil
}

func (m *mcpWire) initialize() error {
	result, err := m.exchange("initialize", map[string]any{"protocolVersion": mcpVersion, "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "smokepod", "version": "1"}})
	if err != nil {
		return err
	}
	if result["protocolVersion"] != mcpVersion {
		return fmt.Errorf("unsupported MCP version, require %s", mcpVersion)
	}
	capabilities, _ := result["capabilities"].(map[string]any)
	if _, ok := capabilities["tools"].(map[string]any); !ok {
		return fmt.Errorf("missing tools capability")
	}
	info, _ := result["serverInfo"].(map[string]any)
	name, _ := info["name"].(string)
	version, _ := info["version"].(string)
	if name == "" || version == "" {
		return fmt.Errorf("missing server name or version")
	}
	m.log.Protocol = mcpVersion
	m.log.Server = suiteExcerpt(name, 128)
	m.log.Version = suiteExcerpt(version, 128)
	m.log.Initialized, err = m.send(map[string]any{"method": "notifications/initialized"})
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	names := map[string]bool{}
	params := map[string]any{}
	for range maxPages {
		result, err = m.exchange("tools/list", params)
		if err != nil {
			return err
		}
		tools, ok := result["tools"].([]any)
		if !ok || len(names)+len(tools) > maxTools {
			return fmt.Errorf("malformed or oversized tool list")
		}
		for _, tool := range tools {
			obj, _ := tool.(map[string]any)
			name, _ := obj["name"].(string)
			schema, _ := obj["inputSchema"].(map[string]any)
			if name == "" || len(name) > 128 || names[name] || schema["type"] != "object" {
				return fmt.Errorf("invalid or duplicate tool definition")
			}
			names[name] = true
		}
		token, more := result["nextCursor"]
		if !more {
			m.log.Tools = slices.Sorted(maps.Keys(names))
			return nil
		}
		cursor, ok := token.(string)
		if !ok || cursor == "" || seen[cursor] {
			return fmt.Errorf("invalid or repeated tools/list cursor")
		}
		seen[cursor] = true
		params["cursor"] = cursor
	}
	return fmt.Errorf("tools/list page limit exceeded")
}

func validateToolResult(result map[string]any) error {
	content, ok := result["content"].([]any)
	if !ok {
		return fmt.Errorf("missing or invalid content array")
	}
	if v, present := result["isError"]; present {
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("invalid isError")
		}
	}
	for _, key := range []string{"structuredContent", "_meta"} {
		if v, present := result[key]; present {
			if _, ok := v.(map[string]any); !ok {
				return fmt.Errorf("invalid %s", key)
			}
		}
	}
	for i, item := range content {
		obj, ok := item.(map[string]any)
		if !ok || !validContent(obj) {
			return fmt.Errorf("invalid content block %d", i)
		}
	}
	return nil
}

func validContent(obj map[string]any) bool {
	validData := func(value any) bool {
		b, ok := value.(string)
		if !ok {
			return false
		}
		_, err := base64.StdEncoding.DecodeString(b)
		return err == nil
	}
	switch obj["type"] {
	case "text":
		_, ok := obj["text"].(string)
		return ok
	case "image", "audio":
		mime, _ := obj["mimeType"].(string)
		return mime != "" && validData(obj["data"])
	case "resource_link":
		name, _ := obj["name"].(string)
		uri, _ := obj["uri"].(string)
		return name != "" && uri != ""
	case "resource":
		resource, _ := obj["resource"].(map[string]any)
		uri, _ := resource["uri"].(string)
		text, hasText := resource["text"]
		blob, hasBlob := resource["blob"]
		_, ok := text.(string)
		return uri != "" && hasText != hasBlob && (ok || validData(blob))
	}
	return false
}
