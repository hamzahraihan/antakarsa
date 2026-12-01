package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// MethodHandler dispatches every method not owned by the transport itself.
// A nil *Error means success; a non-nil Error becomes a JSON-RPC error object.
type MethodHandler interface {
	Handle(ctx context.Context, method string, params json.RawMessage) (any, *Error)
}

// Server is a stdio JSON-RPC server. Handshake state lives in Serve so one
// Server can be reused for another connection.
type Server struct {
	handler MethodHandler
	errOut  io.Writer
}

// New returns a Server that delegates unknown methods to h and writes all
// diagnostics to errOut. stdout is reserved for JSON-RPC messages.
func New(h MethodHandler, errOut io.Writer) *Server {
	if errOut == nil {
		errOut = io.Discard
	}
	return &Server{handler: h, errOut: errOut}
}

// Serve reads newline-delimited requests from in, dispatches them and writes
// responses to out until in reaches EOF or ctx is cancelled. It performs no
// database, git or filesystem work before the handshake is answered.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	br := bufio.NewReader(in)
	handshaken := false

	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("mcp: serve stopped: %w", err)
		}

		line, err := Decode(br)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			fmt.Fprintf(s.errOut, "mcp: decode: %v\n", err)
			return fmt.Errorf("mcp: decode message: %w", err)
		}

		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			fmt.Fprintf(s.errOut, "mcp: invalid JSON: %v\n", err)
			if err := Encode(out, NewError(nil, CodeParseError, "parse error")); err != nil {
				return fmt.Errorf("mcp: encode parse error: %w", err)
			}
			continue
		}

		result, rpcErr := s.dispatch(ctx, req, &handshaken)
		if IsNotification(req) {
			continue
		}
		resp := Response{JSONRPC: "2.0", ID: req.ID}
		if rpcErr != nil {
			resp.Error = rpcErr
		} else {
			if result == nil {
				result = map[string]any{}
			}
			resp.Result = result
		}
		if err := Encode(out, resp); err != nil {
			return fmt.Errorf("mcp: encode response: %w", err)
		}
	}
}

// dispatch handles one request. The deferred recover is scoped to this single
// request so a panic in a handler becomes a -32603 error without killing the
// serve loop.
func (s *Server) dispatch(ctx context.Context, req Request, handshaken *bool) (result any, rpcErr *Error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(s.errOut, "mcp: panic in method %q: %v\n", req.Method, r)
			result = nil
			rpcErr = &Error{Code: CodeInternalError, Message: "internal error"}
		}
	}()

	if req.JSONRPC != "2.0" {
		return nil, &Error{Code: CodeInvalidRequest, Message: `invalid request: jsonrpc must be "2.0"`}
	}
	if req.Method == "" {
		return nil, &Error{Code: CodeInvalidRequest, Message: "invalid request: method is required"}
	}

	switch req.Method {
	case "initialize":
		// Some hosts (for example OpenCode) send a discovery initialize probe
		// before their real one. Treat initialize as idempotent so both calls
		// succeed and the host can attach the tools namespace.
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &p); err != nil {
				return nil, &Error{Code: CodeInvalidParams, Message: "invalid params: " + err.Error()}
			}
		}
		*handshaken = true
		return Initialize(p.ProtocolVersion), nil
	case "server/discover":
		*handshaken = true
		return Discover(), nil
	case "ping":
		return Ping(), nil
	case "notifications/initialized", "notifications/cancelled":
		return nil, nil
	}

	if !*handshaken {
		return nil, &Error{Code: CodeInvalidParams, Message: "initialize required"}
	}
	if s.handler == nil {
		return nil, &Error{Code: CodeInternalError, Message: "no method handler configured"}
	}
	return s.handler.Handle(ctx, req.Method, req.Params)
}
