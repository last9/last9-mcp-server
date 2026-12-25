package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const stdioReadBufferSize = 64 << 10

func newStdioTransport(in io.ReadCloser, out io.Writer) mcp.Transport {
	// Serve applies this itself, but cannot see through wrapNotifyTransport.
	return last9mcp.RejectReusedBatchIDs(&mcp.IOTransport{
		Reader: &messageFilter{Closer: in, in: bufio.NewReaderSize(in, stdioReadBufferSize), out: out},
		Writer: nopWriteCloser{out},
	})
}

// maxMessageLength is the longest message the SDK accepts: it counts the
// newline before a message against [mcp.DefaultMaxLineLength].
const maxMessageLength = mcp.DefaultMaxLineLength - 1

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// messageFilter answers lines that are not JSON-RPC messages and hides them from
// the SDK, whose stdio transport ends the session on the first one it reads.
// See https://github.com/modelcontextprotocol/go-sdk/issues/1209.
type messageFilter struct {
	io.Closer
	in      *bufio.Reader
	out     io.Writer
	lineBuf []byte
	pending []byte
	err     error
}

func (f *messageFilter) Read(p []byte) (int, error) {
	for len(f.pending) == 0 {
		if f.err != nil {
			return 0, f.err
		}
		var (
			line    []byte
			tooLong bool
		)
		line, tooLong, f.err = f.readLine()
		// The SDK rejects any byte but a line ending after a message, so forward
		// the message alone.
		line = bytes.TrimSpace(line)
		if len(line) == 0 && !tooLong {
			continue
		}
		var rejection *jsonrpc.Response
		if tooLong || len(line) > maxMessageLength {
			rejection = &jsonrpc.Response{Error: &jsonrpc.Error{Code: jsonrpc.CodeInvalidRequest, Message: fmt.Sprintf("invalid request: message longer than %d bytes", maxMessageLength)}}
		} else {
			rejection = rejectLine(line)
		}
		if rejection != nil {
			slog.Warn("rejected stdio input", "error", rejection.Error)
			reply, err := jsonrpc.EncodeMessage(rejection)
			if err != nil {
				return 0, err
			}
			if _, err := f.out.Write(append(reply, '\n')); err != nil {
				return 0, err
			}
			continue
		}
		f.pending = append(line, '\n')
		f.lineBuf = f.pending
	}
	n := copy(p, f.pending)
	f.pending = f.pending[n:]
	return n, nil
}

// readLine reads up to the next newline. Past maxMessageLength plus a CRLF it
// stops buffering, discards the rest of the line and reports it as too long.
func (f *messageFilter) readLine() (line []byte, tooLong bool, err error) {
	f.lineBuf = f.lineBuf[:0]
	for {
		var chunk []byte
		chunk, err = f.in.ReadSlice('\n')
		if !tooLong {
			f.lineBuf = append(f.lineBuf, chunk...)
			if len(f.lineBuf) > maxMessageLength+2 {
				f.lineBuf, tooLong = nil, true
			}
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return f.lineBuf, tooLong, err
		}
	}
}

type wireEnvelope struct {
	VersionTag string          `json:"jsonrpc"`
	ID         json.RawMessage `json:"id"`
	Method     json.RawMessage `json:"method"`
	Error      *jsonrpc.Error  `json:"error,omitempty"`
}

// rejectLine returns the error response for a line the SDK cannot decode, or nil.
func rejectLine(line []byte) *jsonrpc.Response {
	switch line[0] {
	case '{':
		var env wireEnvelope
		err := json.Unmarshal(line, &env)
		if err != nil {
			var synErr *json.SyntaxError
			if errors.As(err, &synErr) || !json.Valid(line) {
				return parseErrorResponse()
			}
		}
		if id, _, ok := checkMessage(line, &env, err); !ok {
			return invalidRequestResponse(id)
		}
		return nil
	case '[':
		var batch []json.RawMessage
		if err := json.Unmarshal(line, &batch); err != nil {
			var synErr *json.SyntaxError
			if errors.As(err, &synErr) || !json.Valid(line) {
				return parseErrorResponse()
			}
			return invalidRequestResponse(jsonrpc.ID{})
		}
		if isValidBatch(batch) {
			return nil
		}
		return invalidRequestResponse(jsonrpc.ID{})
	default:
		if !json.Valid(line) {
			return parseErrorResponse()
		}
		return invalidRequestResponse(jsonrpc.ID{})
	}
}

func parseErrorResponse() *jsonrpc.Response {
	return &jsonrpc.Response{Error: &jsonrpc.Error{Code: jsonrpc.CodeParseError, Message: "parse error: expected one JSON message per line"}}
}

func invalidRequestResponse(id jsonrpc.ID) *jsonrpc.Response {
	return &jsonrpc.Response{
		ID:    id,
		Error: &jsonrpc.Error{Code: jsonrpc.CodeInvalidRequest, Message: "invalid request: not a JSON-RPC 2.0 message"},
	}
}

// validateWireEnvelope checks one decoded object and returns the request ID to
// echo when validation fails.
func validateWireEnvelope(env *wireEnvelope) (jsonrpc.ID, bool) {
	id, idErr := parseExactID(env.ID)
	echoID := jsonrpc.ID{}
	if len(env.Method) > 0 && idErr == nil {
		echoID = id
	}
	if env.VersionTag != "2.0" || idErr != nil {
		return echoID, false
	}
	if len(env.Method) > 0 {
		var method string
		if json.Unmarshal(env.Method, &method) != nil {
			return echoID, false
		}
		return id, true
	}
	if !id.IsValid() {
		return jsonrpc.ID{}, false
	}
	return id, true
}

// checkMessage reports whether the SDK can decode obj, a valid JSON object
// json.Unmarshal decoded into env with decodeErr. On failure id is the ID to
// echo; on success call reports a request expecting a reply with ID id.
func checkMessage(obj []byte, env *wireEnvelope, decodeErr error) (id jsonrpc.ID, call, ok bool) {
	// encoding/json matches struct fields case-insensitively but the SDK does
	// not, so env may hold fields the SDK never sees: ask the SDK instead.
	if hasCaseVariantKey(obj) {
		return checkMessageCaseSensitively(obj)
	}
	if decodeErr != nil {
		return requestID(obj), false, false
	}
	id, ok = validateWireEnvelope(env)
	return id, ok && len(env.Method) > 0 && id.IsValid(), ok
}

var wireEnvelopeKeys = [][]byte{[]byte("jsonrpc"), []byte("id"), []byte("method"), []byte("error")}

// hasCaseVariantKey reports whether obj has a top-level key that matches a
// wireEnvelope field only case-insensitively, like "JSONRPC" or "Method".
func hasCaseVariantKey(obj []byte) bool {
	found := false
	eachMember(obj, func(key, _ []byte) {
		name := key[1 : len(key)-1]
		if bytes.IndexByte(name, '\\') >= 0 {
			name = []byte(unquoteKey(key))
		}
		for _, field := range wireEnvelopeKeys {
			if !bytes.Equal(name, field) && bytes.EqualFold(name, field) {
				found = true
			}
		}
	})
	return found
}

// checkMessageCaseSensitively is checkMessage using the SDK's own decoder.
// It parses obj twice more, so it is kept off the common path.
func checkMessageCaseSensitively(obj []byte) (id jsonrpc.ID, call, ok bool) {
	var rawID json.RawMessage
	hasMethod := false
	eachMember(obj, func(key, value []byte) {
		switch unquoteKey(key) {
		case "id":
			rawID = value
		case "method":
			hasMethod = true
		}
	})
	id, idErr := parseExactID(rawID)
	if idErr != nil {
		return jsonrpc.ID{}, false, false
	}
	message, err := jsonrpc.DecodeMessage(obj)
	if err != nil {
		if !hasMethod {
			id = jsonrpc.ID{}
		}
		return id, false, false
	}
	request, isRequest := message.(*jsonrpc.Request)
	return id, isRequest && request.IsCall(), true
}

// unquoteKey returns the value of key, a JSON string literal.
func unquoteKey(key []byte) string {
	if bytes.IndexByte(key, '\\') < 0 {
		return string(key[1 : len(key)-1])
	}
	var name string
	if json.Unmarshal(key, &name) != nil {
		return ""
	}
	return name
}

// eachMember calls visit with the raw key and value of each member of obj, a
// syntactically valid JSON object, in order.
func eachMember(obj []byte, visit func(key, value []byte)) {
	i := bytes.IndexByte(obj, '{') + 1
	for {
		start := bytes.IndexByte(obj[i:], '"')
		if start < 0 {
			return
		}
		i += start
		keyEnd := endOfString(obj, i)
		key := obj[i:keyEnd]
		i = keyEnd + bytes.IndexByte(obj[keyEnd:], ':') + 1
		valueStart := i
		i = endOfValue(obj, i)
		visit(key, bytes.TrimSpace(obj[valueStart:i]))
		if obj[i] == '}' {
			return
		}
		i++
	}
}

// endOfString returns the index just past the string literal starting at i.
func endOfString(data []byte, i int) int {
	for {
		i += 1 + bytes.IndexByte(data[i+1:], '"')
		backslashes := 0
		for data[i-1-backslashes] == '\\' {
			backslashes++
		}
		if backslashes%2 == 0 {
			return i + 1
		}
	}
}

// endOfValue returns the index of the ',' or '}' that ends the object member
// value starting at i.
func endOfValue(data []byte, i int) int {
	depth := 0
	for ; ; i++ {
		switch data[i] {
		case '"':
			i = endOfString(data, i) - 1
		case '{', '[':
			depth++
		case '}', ']':
			if depth == 0 {
				return i
			}
			depth--
		case ',':
			if depth == 0 {
				return i
			}
		}
	}
}

func isValidBatch(batch []json.RawMessage) bool {
	if len(batch) == 0 {
		return false
	}
	// The SDK also ends the session on a batch that repeats a request ID.
	calls := make(map[jsonrpc.ID]bool, len(batch))
	for _, message := range batch {
		trimmed := bytes.TrimSpace(message)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return false
		}
		var env wireEnvelope
		id, call, ok := checkMessage(trimmed, &env, json.Unmarshal(trimmed, &env))
		if !ok {
			return false
		}
		if call {
			if calls[id] {
				return false
			}
			calls[id] = true
		}
	}
	return true
}

// requestID is the zero ID, which is omitted on the wire, unless line is a
// request whose ID can be echoed.
func requestID(line []byte) jsonrpc.ID {
	var request struct {
		Method json.RawMessage `json:"method"`
		ID     json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal(line, &request); err != nil || request.Method == nil {
		return jsonrpc.ID{}
	}
	id, err := parseExactID(request.ID)
	if err != nil {
		return jsonrpc.ID{}
	}
	return id
}

// parseExactID converts a JSON "id" literal like [jsonrpc.MakeID], rejecting
// numbers that are not int64 literals (0.1 would otherwise truncate to 0).
func parseExactID(raw json.RawMessage) (jsonrpc.ID, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return jsonrpc.ID{}, nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return jsonrpc.ID{}, err
		}
		return jsonrpc.MakeID(s)
	}
	if raw[0] == '-' || (raw[0] >= '0' && raw[0] <= '9') {
		if _, err := strconv.ParseInt(string(raw), 10, 64); err != nil {
			return jsonrpc.ID{}, fmt.Errorf("request ID %s is not an integer", raw)
		}
		return jsonrpc.MakeID(json.Number(raw))
	}
	return jsonrpc.ID{}, errors.New("request ID is not a string, integer, or null")
}
