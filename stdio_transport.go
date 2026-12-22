package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func newStdioTransport(in io.ReadCloser, out io.Writer) mcp.Transport {
	return &mcp.IOTransport{
		Reader: &messageFilter{Closer: in, in: bufio.NewReader(in), out: out},
		Writer: nopWriteCloser{out},
	}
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
	}
	n := copy(p, f.pending)
	f.pending = f.pending[n:]
	return n, nil
}

// readLine reads up to the next newline. Past maxMessageLength plus a CRLF it
// stops buffering, discards the rest of the line and reports it as too long.
func (f *messageFilter) readLine() (line []byte, tooLong bool, err error) {
	for {
		var chunk []byte
		chunk, err = f.in.ReadSlice('\n')
		if !tooLong {
			line = append(line, chunk...)
			if len(line) > maxMessageLength+2 {
				line, tooLong = nil, true
			}
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, tooLong, err
		}
	}
}

// rejectLine returns the error response for a line the SDK cannot decode, or nil.
func rejectLine(line []byte) *jsonrpc.Response {
	if !json.Valid(line) {
		return &jsonrpc.Response{Error: &jsonrpc.Error{Code: jsonrpc.CodeParseError, Message: "parse error: expected one JSON message per line"}}
	}
	if isMessageOrBatch(line) {
		return nil
	}
	return &jsonrpc.Response{
		ID:    requestID(line),
		Error: &jsonrpc.Error{Code: jsonrpc.CodeInvalidRequest, Message: "invalid request: not a JSON-RPC 2.0 message"},
	}
}

func isMessageOrBatch(line []byte) bool {
	var batch []json.RawMessage
	if err := json.Unmarshal(line, &batch); err != nil {
		batch = []json.RawMessage{line}
	}
	// The SDK also ends the session on a batch that repeats a request ID.
	calls := make(map[jsonrpc.ID]bool)
	for _, message := range batch {
		decoded, err := jsonrpc.DecodeMessage(message)
		if err != nil {
			return false
		}
		if request, ok := decoded.(*jsonrpc.Request); ok && request.IsCall() {
			if calls[request.ID] {
				return false
			}
			calls[request.ID] = true
		}
	}
	return len(batch) > 0
}

// requestID is the zero ID, which is omitted on the wire, unless line is a
// request whose ID can be echoed.
func requestID(line []byte) jsonrpc.ID {
	var request struct {
		ID     any             `json:"id"`
		Method json.RawMessage `json:"method"`
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.UseNumber()
	if err := decoder.Decode(&request); err != nil || request.Method == nil {
		return jsonrpc.ID{}
	}
	id, err := jsonrpc.MakeID(request.ID)
	if err != nil {
		return jsonrpc.ID{}
	}
	return id
}
