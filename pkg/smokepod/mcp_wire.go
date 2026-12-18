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
	"strings"
	"sync/atomic"
)

const (
	mcpVersion = "2025-11-25"
	maxFrame   = 1 << 20
	maxFrames  = 256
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
	ctx       context.Context
	in        io.Writer
	out       <-chan mcpFrame
	log       *MCPLaunch
	sent      int
	remaining *int64
	partial   bool
}

type mcpFrame struct {
	data    []byte
	more    bool
	partial bool
}

// The queue holds at most one connection's bounded input. Keep reading
// while a large request or pong blocks the single writer.
func readFrames(ctx context.Context, stdout *mcpStream, out chan<- mcpFrame) error {
	reader := bufio.NewReaderSize(stdout, maxFrame+1)
	for n := 0; ; n++ {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		line, err := reader.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			return fmt.Errorf("MCP frame byte limit exceeded")
		}
		if err == io.EOF && len(line) == 0 {
			return nil
		}
		if err != nil {
			return fmt.Errorf("missing or incomplete MCP frame: %w", err)
		}
		if n >= maxFrames {
			return fmt.Errorf("MCP frame count exceeded")
		}
		data := bytes.Clone(line[:len(line)-1])
		buffered, _ := reader.Peek(reader.Buffered())
		more := stdout.terminal || bytes.IndexByte(buffered, '\n') >= 0
		out <- mcpFrame{data: data, more: more, partial: !more && len(buffered) != 0}
	}
}

// Keep IDs unpredictable so a queued unsolicited response cannot satisfy
// a subsequent request. Use the integer range shared by JSON peers.
func requestID() int64 {
	var b [8]byte
	rand.Read(b[:])
	return int64(binary.BigEndian.Uint64(b[:]) & ((1 << 53) - 1))
}

func marshalMessage(msg map[string]any, opts ...json.Options) ([]byte, error) {
	msg["jsonrpc"] = "2.0"
	return json.Marshal(msg, append(opts, json.Deterministic(true))...)
}

func (m *mcpWire) send(msg map[string]any) (*Evidence, error) {
	if err := context.Cause(m.ctx); err != nil {
		return nil, err
	}
	data, err := marshalMessage(msg)
	if err != nil {
		return nil, err
	}
	m.sent += len(data) + 1
	if len(data) > maxFrame || m.sent > maxStreamBytes {
		return nil, fmt.Errorf("MCP request byte limit exceeded")
	}
	if err := context.Cause(m.ctx); err != nil {
		return nil, err
	}
	if left := atomic.LoadInt64(m.remaining); left < 0 || left == 0 && msg["method"] != nil {
		return nil, fmt.Errorf("MCP aggregate byte limit exceeded")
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

// The decoder already validated number syntax. Peer integers need not
// fit our generated ID range or the signed error-code representation.
func integerToken(v any) bool {
	n, ok := v.(jsontext.Value)
	return ok && !bytes.ContainsAny(n, ".eE")
}

func validPeerID(v any) bool {
	_, str := v.(string)
	return str || integerToken(v)
}

func optionalField[T any](obj map[string]any, key string) bool {
	value, present := obj[key]
	_, ok := value.(T)
	return !present || ok
}

func validNotification(method string, params map[string]any) bool {
	switch method {
	case "ping":
		return false
	case "notifications/message":
		_, data := params["data"]
		switch params["level"] {
		case "alert", "critical", "debug", "emergency", "error", "info", "notice", "warning":
			return data && optionalField[string](params, "logger")
		}
		return false
	case "notifications/progress":
		_, progress := params["progress"].(jsontext.Value)
		return progress && validPeerID(params["progressToken"]) && optionalField[jsontext.Value](params, "total") && optionalField[string](params, "message")
	case "notifications/cancelled":
		id, present := params["requestId"]
		return params != nil && (!present || validPeerID(id)) && optionalField[string](params, "reason")
	case "notifications/resources/updated":
		_, ok := params["uri"].(string)
		return ok
	case "notifications/elicitation/complete":
		_, ok := params["elicitationId"].(string)
		return ok
	case "notifications/tasks/status":
		for _, key := range []string{"taskId", "createdAt", "lastUpdatedAt"} {
			if _, ok := params[key].(string); !ok {
				return false
			}
		}
		ttl, present := params["ttl"]
		poll, hasPoll := params["pollInterval"]
		switch params["status"] {
		case "working", "input_required", "completed", "failed", "cancelled":
			return present && (ttl == nil || integerToken(ttl)) && (!hasPoll || integerToken(poll)) && optionalField[string](params, "statusMessage")
		}
		return false
	}
	return true
}

type mcpReadMode uint8

const (
	mcpReady mcpReadMode = iota
	mcpBeforeClose
	mcpDrain
)

func (m *mcpWire) receive(pending *MCPExchange, mode mcpReadMode) (map[string]any, error) {
	var result map[string]any
	// A partial notification may need the next request to finish. Before
	// closing stdin, wait for that line in case it is a ping needing a reply.
	for more := false; pending != nil || more || len(m.out) != 0 ||
		mode == mcpDrain || mode == mcpBeforeClose && m.partial; {
		frame, ok := <-m.out
		if !ok {
			if err := context.Cause(m.ctx); err != nil {
				return nil, err
			}
			if pending != nil {
				return nil, fmt.Errorf("missing MCP reply: %w", io.EOF)
			}
			break
		}
		more, m.partial = frame.more, frame.partial
		msg, err := decodeFrame(frame.data)
		if err != nil {
			return nil, err
		}
		if _, present := msg["method"]; present {
			if err := m.serverMessage(msg); err != nil {
				return nil, err
			}
			continue
		}
		if pending == nil {
			return nil, fmt.Errorf("unsolicited MCP reply")
		}
		result, err = pending.acceptReply(msg, frame.data)
		if err != nil {
			return nil, err
		}
		pending = nil
	}
	// The reader can cancel after queuing a complete reply. Keep its
	// evidence before returning the fault, without allowing another send.
	return result, context.Cause(m.ctx)
}

func (m *mcpWire) serverMessage(msg map[string]any) error {
	name, _ := msg["method"].(string)
	params, _ := msg["params"].(map[string]any)
	_, result := msg["result"]
	_, failure := msg["error"]
	if result || failure || name == "" || !optionalField[map[string]any](msg, "params") || !optionalField[map[string]any](params, "_meta") {
		return fmt.Errorf("malformed server message")
	}
	id, hasID := msg["id"]
	if !hasID {
		if !validNotification(name, params) {
			return fmt.Errorf("invalid server notification %s", suiteName(name))
		}
		m.log.Notifications++
		return nil
	}
	meta, _ := params["_meta"].(map[string]any)
	token, hasToken := meta["progressToken"]
	if name != "ping" || !validPeerID(id) || hasToken && !validPeerID(token) {
		return fmt.Errorf("unsupported server request or ID")
	}
	if _, err := m.send(map[string]any{"id": id, "result": map[string]any{}}); err != nil {
		if context.Cause(m.ctx) != nil || atomic.LoadInt64(m.remaining) < 0 {
			// A stream fault stops sends but a reply can be queued behind this ping.
			return nil
		}
		return err
	}
	m.log.Pings++
	return nil
}

func (x *MCPExchange) acceptReply(msg map[string]any, line []byte) (map[string]any, error) {
	_, result := msg["result"]
	_, failure := msg["error"]
	_, hasParams := msg["params"]
	value, ok := rpcInteger(msg["id"])
	if !ok || value != x.ID || result == failure || hasParams {
		return nil, fmt.Errorf("invalid JSON-RPC envelope or response ID")
	}
	ev := evidence("json", line)
	x.Reply = &ev
	if failure {
		obj, _ := msg["error"].(map[string]any)
		code, number := rpcInteger(obj["code"])
		_, message := obj["message"].(string)
		if !number || !message {
			return nil, fmt.Errorf("invalid JSON-RPC error")
		}
		x.Kind = "error"
		x.ErrorCode = &code
		return nil, nil
	}
	obj, ok := msg["result"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("expected a result object")
	}
	if x.Method == "tools/call" {
		if err := validateToolResult(obj); err != nil {
			return nil, err
		}
		if obj["isError"] == true {
			x.Kind = "toolError"
			return obj, nil
		}
	}
	x.Kind = "result"
	return obj, nil
}

func initializedNotification() map[string]any {
	return map[string]any{"method": "notifications/initialized"}
}

func (x MCPExchange) request(params map[string]any) map[string]any {
	switch x.Method {
	case "initialize":
		params = map[string]any{"protocolVersion": mcpVersion, "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "smokepod", "version": "1"}}
	case "tools/call":
		params = map[string]any{"name": x.Tool, "arguments": params}
	}
	return map[string]any{"method": x.Method, "params": params, "id": x.ID}
}

func (m *mcpWire) exchange(request MCPExchange, params map[string]any) (map[string]any, error) {
	if _, err := m.receive(nil, mcpReady); err != nil {
		return nil, err
	}
	request.ID = requestID()
	for slices.ContainsFunc(m.log.Exchanges, func(x MCPExchange) bool { return x.ID == request.ID }) {
		request.ID = requestID()
	}
	m.log.Exchanges = append(m.log.Exchanges, request)
	x := &m.log.Exchanges[len(m.log.Exchanges)-1]
	var err error
	x.Request, err = m.send(x.request(params))
	if err != nil {
		return nil, err
	}
	result, err := m.receive(x, mcpReady)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", x.Method, err)
	}
	if x.ErrorCode != nil && x.Method != "tools/call" {
		return nil, fmt.Errorf("%s returned JSON-RPC error %d", x.Method, *x.ErrorCode)
	}
	return result, nil
}

func (l *MCPLaunch) negotiate(result map[string]any) error {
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
	l.Protocol = mcpVersion
	l.Server = suiteExcerpt(name, 128)
	l.Version = suiteExcerpt(version, 128)
	return nil
}

type toolDiscovery struct {
	names   map[string]bool
	cursors map[string]bool
}

func newToolDiscovery() toolDiscovery {
	return toolDiscovery{names: map[string]bool{}, cursors: map[string]bool{}}
}

func (d toolDiscovery) page(result map[string]any) (string, error) {
	tools, ok := result["tools"].([]any)
	if !ok || len(d.names)+len(tools) > maxTools {
		return "", fmt.Errorf("malformed or oversized tool list")
	}
	for _, tool := range tools {
		obj, _ := tool.(map[string]any)
		name, _ := obj["name"].(string)
		schema, _ := obj["inputSchema"].(map[string]any)
		if name == "" || len(name) > 128 || d.names[name] || schema["type"] != "object" {
			return "", fmt.Errorf("invalid or duplicate tool definition")
		}
		d.names[name] = true
	}
	token, more := result["nextCursor"]
	if !more {
		return "", nil
	}
	cursor, ok := token.(string)
	if !ok || cursor == "" || d.cursors[cursor] {
		return "", fmt.Errorf("invalid or repeated tools/list cursor")
	}
	d.cursors[cursor] = true
	return cursor, nil
}

func (m *mcpWire) initialize() error {
	result, err := m.exchange(MCPExchange{Method: "initialize"}, nil)
	if err != nil {
		return err
	}
	if err := m.log.negotiate(result); err != nil {
		return err
	}
	m.log.Initialized, err = m.send(initializedNotification())
	if err != nil {
		return err
	}
	discovery := newToolDiscovery()
	params := map[string]any{}
	for range maxPages {
		result, err = m.exchange(MCPExchange{Method: "tools/list"}, params)
		if err != nil {
			return err
		}
		cursor, err := discovery.page(result)
		if err != nil {
			return err
		}
		if cursor == "" {
			m.log.Tools = slices.Sorted(maps.Keys(discovery.names))
			return nil
		}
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

// Compare the decimal point with the significant digits of an already
// validated number. Avoid floating-point rounding and expanding exponents.
func contentNumber(v any) (inUnitInterval, integral bool) {
	raw, ok := v.(jsontext.Value)
	if !ok {
		return false, false
	}
	s, negative := strings.CutPrefix(string(raw), "-")
	var exponent int64
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		// ParseInt saturates beyond 32 bits, well past any frame's digit count.
		exponent, _ = strconv.ParseInt(s[i+1:], 10, 32)
		s = s[:i]
	}
	whole, fraction, _ := strings.Cut(s, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return true, true
	}
	point := int64(len(digits)-len(fraction)) + exponent
	significant := strings.TrimRight(digits, "0")
	return !negative && (point <= 0 || point == 1 && significant == "1"), point >= int64(len(significant))
}

func validContent(obj map[string]any) bool {
	if !optionalField[map[string]any](obj, "_meta") || !optionalField[map[string]any](obj, "annotations") {
		return false
	}
	if a, ok := obj["annotations"].(map[string]any); ok {
		if !optionalField[string](a, "lastModified") || !optionalField[[]any](a, "audience") {
			return false
		}
		audience, _ := a["audience"].([]any)
		for _, role := range audience {
			if role != "user" && role != "assistant" {
				return false
			}
		}
		if priority, present := a["priority"]; present {
			if valid, _ := contentNumber(priority); !valid {
				return false
			}
		}
	}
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
		size, present := obj["size"]
		_, integral := contentNumber(size)
		if !optionalField[[]any](obj, "icons") || present && !integral {
			return false
		}
		icons, _ := obj["icons"].([]any)
		for _, item := range icons {
			icon, _ := item.(map[string]any)
			_, src := icon["src"].(string)
			theme, hasTheme := icon["theme"]
			if !src || hasTheme && theme != "dark" && theme != "light" || !optionalField[string](icon, "mimeType") || !optionalField[[]any](icon, "sizes") {
				return false
			}
			sizes, _ := icon["sizes"].([]any)
			for _, size := range sizes {
				if _, ok := size.(string); !ok {
					return false
				}
			}
		}
		return name != "" && uri != "" && optionalField[string](obj, "description") && optionalField[string](obj, "title") && optionalField[string](obj, "mimeType")
	case "resource":
		resource, _ := obj["resource"].(map[string]any)
		uri, _ := resource["uri"].(string)
		text, hasText := resource["text"]
		blob, hasBlob := resource["blob"]
		_, ok := text.(string)
		return uri != "" && hasText != hasBlob && (ok || validData(blob)) && optionalField[string](resource, "mimeType") && optionalField[map[string]any](resource, "_meta")
	}
	return false
}
