// Package mcp implements the stdio JSON-RPC 2.0 transport used by antakarsa mcp.
// It owns framing, the initialization handshake and request dispatch. Tool and
// resource methods are supplied by a MethodHandler; this package never opens a
// database, runs git or reads files before the handshake has been answered.
package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Standard JSON-RPC 2.0 error codes.
const (
	// CodeParseError reports invalid JSON received from the client.
	CodeParseError = -32700
	// CodeInvalidRequest reports a structurally invalid request.
	CodeInvalidRequest = -32600
	// CodeMethodNotFound reports a method the server does not implement.
	CodeMethodNotFound = -32601
	// CodeInvalidParams reports malformed or missing method parameters.
	CodeInvalidParams = -32602
	// CodeInternalError reports an unexpected server-side failure.
	CodeInternalError = -32603
)

// maxMessageSize is the largest single framed message accepted on stdin.
const maxMessageSize = 1 << 20

// Request is one JSON-RPC 2.0 request. ID and Params stay as raw JSON so the
// server can echo an identifier of any JSON type and hand parameters to the
// method handler without re-encoding them.
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Error is the JSON-RPC error object carried in a Response.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// Response is one JSON-RPC 2.0 response. Exactly one of Result and Error is
// populated for a request; notifications produce no Response at all.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// Decode reads one newline-delimited message from r and returns its bytes
// without the trailing newline. A message larger than 1 MiB is rejected. A
// clean EOF before any bytes returns io.EOF; a partial message at EOF returns
// io.ErrUnexpectedEOF wrapped with context. Newlines are handled only as frame
// delimiters here; JSON validity is checked by the caller.
func Decode(r *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		size := len(buf) + len(chunk)
		if err == nil {
			size-- // the delimiter is not part of the message
		}
		if size > maxMessageSize {
			return nil, fmt.Errorf("mcp: message exceeds %d bytes", maxMessageSize)
		}
		buf = append(buf, chunk...)
		if err == nil {
			line := buf[:len(buf)-1]
			if len(line) > 0 && line[len(line)-1] == '\r' {
				line = line[:len(line)-1]
			}
			return line, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			if len(buf) == 0 {
				return nil, io.EOF
			}
			return nil, fmt.Errorf("mcp: incomplete message at EOF: %w", io.ErrUnexpectedEOF)
		}
		return nil, fmt.Errorf("mcp: read message: %w", err)
	}
}

// Encode writes v as compact JSON followed by a newline. It never indents:
// stdout carries one JSON-RPC message per line and nothing else.
func Encode(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("mcp: marshal message: %w", err)
	}
	b = append(b, '\n')
	if _, err := w.Write(b); err != nil {
		return fmt.Errorf("mcp: write message: %w", err)
	}
	return nil
}

// IsNotification reports whether req is a notification: its id is absent or
// null. Notifications must never receive a response.
func IsNotification(req Request) bool {
	return len(req.ID) == 0 || bytes.Equal(bytes.TrimSpace(req.ID), []byte("null"))
}

// NewError builds an error Response for id with the given JSON-RPC code and
// message. A nil id produces the null identifier required for parse errors.
func NewError(id json.RawMessage, code int, msg string) Response {
	return Response{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &Error{Code: code, Message: msg},
	}
}
