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

// sdkMaxNestingDepth is the deepest JSON nesting the SDK decodes: see
// checkMaxDepth in the go-sdk's internal/json package.
const sdkMaxNestingDepth = 1000

// rejectLine returns the error response for a line the SDK cannot decode, or nil.
// The SDK's decoder decides acceptance; the rest only shapes the reply.
func rejectLine(line []byte) *jsonrpc.Response {
	switch line[0] {
	case '{':
		// DecodeMessage ignores data after the first value; the transport does not.
		if !json.Valid(line) {
			return parseErrorResponse()
		}
		if _, _, ok := checkMessage(line); !ok {
			return invalidRequestResponse(requestID(line))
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
		// The SDK decodes the whole batch, so the array counts toward the limit.
		if isValidBatch(batch) && !exceedsNestingDepth(line, sdkMaxNestingDepth) {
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

// checkMessage reports whether the SDK decodes obj, a JSON object, with an ID
// it does not truncate; on success call reports a request expecting a reply
// with ID id.
func checkMessage(obj []byte) (id jsonrpc.ID, call, ok bool) {
	message, err := jsonrpc.DecodeMessage(obj)
	if err != nil {
		return jsonrpc.ID{}, false, false
	}
	rawID, _ := idAndMethod(obj)
	if _, err := parseExactID(rawID); err != nil {
		return jsonrpc.ID{}, false, false
	}
	if request, isRequest := message.(*jsonrpc.Request); isRequest {
		return request.ID, request.IsCall(), true
	}
	return message.(*jsonrpc.Response).ID, false, true
}

// requestID is the zero ID, which is omitted on the wire, unless obj, a valid
// JSON object, is a request whose ID can be echoed.
func requestID(obj []byte) jsonrpc.ID {
	rawID, hasMethod := idAndMethod(obj)
	if !hasMethod {
		return jsonrpc.ID{}
	}
	id, err := parseExactID(rawID)
	if err != nil {
		return jsonrpc.ID{}
	}
	return id
}

// idAndMethod returns the raw "id" of obj, a valid JSON object, and whether it
// has a "method", matching keys case-sensitively like the SDK.
func idAndMethod(obj []byte) (rawID json.RawMessage, hasMethod bool) {
	eachMember(obj, func(key, value []byte) {
		switch unquoteKey(key) {
		case "id":
			rawID = value
		case "method":
			hasMethod = true
		}
	})
	return rawID, hasMethod
}

// exceedsNestingDepth reports whether objects and arrays in data, valid JSON,
// nest deeper than limit.
func exceedsNestingDepth(data []byte, limit int) bool {
	depth := 0
	for i := 0; i < len(data); i++ {
		switch data[i] {
		case '"':
			i = endOfString(data, i) - 1
		case '{', '[':
			depth++
			if depth > limit {
				return true
			}
		case '}', ']':
			depth--
		}
	}
	return false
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
		id, call, ok := checkMessage(trimmed)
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
