package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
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

// syncWriter serialises writes from the read loop and the request goroutines so
// stdout carries whole JSON-RPC messages, never interleaved bytes.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(p)
}

// Serve reads newline-delimited requests from in and dispatches them until in
// reaches EOF or ctx is cancelled. Each tool request runs in its own goroutine
// with its own cancellable context, so a long wait never blocks a ping, while
// the handshake methods are answered inline to keep handshake-first ordering.
// All stdout writes are serialised. It performs no database, git or filesystem
// work before the handshake is answered.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) (err error) {
	br := bufio.NewReader(in)
	stdout := &syncWriter{w: out}
	errOut := &syncWriter{w: s.errOut}

	var (
		wg         sync.WaitGroup
		inflightMu sync.Mutex
		inflight   = map[string]context.CancelFunc{}
		handshaken bool
	)

	// On return, let every in-flight request finish before the caller reads
	// the output or the server is reused. A stop caused by ctx (or a decode
	// failure) also cancels them; a clean EOF waits for them, like the serial
	// serve loop did.
	defer func() {
		if err != nil {
			inflightMu.Lock()
			for _, cancel := range inflight {
				cancel()
			}
			inflightMu.Unlock()
		}
		wg.Wait()
	}()

	writeResponse := func(id json.RawMessage, result any, rpcErr *Error) error {
		resp := Response{JSONRPC: "2.0", ID: id}
		if rpcErr != nil {
			resp.Error = rpcErr
		} else {
			if result == nil {
				result = map[string]any{}
			}
			resp.Result = singleEncoded(result)
		}
		return Encode(stdout, resp)
	}

	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("mcp: serve stopped: %w", err)
		}

		line, err := Decode(br)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			fmt.Fprintf(errOut, "mcp: decode: %v\n", err)
			return fmt.Errorf("mcp: decode message: %w", err)
		}

		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			fmt.Fprintf(errOut, "mcp: invalid JSON: %v\n", err)
			if err := Encode(stdout, NewError(nil, CodeParseError, "parse error")); err != nil {
				return fmt.Errorf("mcp: encode parse error: %w", err)
			}
			continue
		}

		if IsNotification(req) {
			if req.Method == "notifications/cancelled" {
				s.cancelRequest(req.Params, inflight, &inflightMu)
			}
			continue
		}

		if req.JSONRPC != "2.0" {
			if err := writeResponse(req.ID, nil, &Error{Code: CodeInvalidRequest, Message: `invalid request: jsonrpc must be "2.0"`}); err != nil {
				return fmt.Errorf("mcp: encode response: %w", err)
			}
			continue
		}
		if req.Method == "" {
			if err := writeResponse(req.ID, nil, &Error{Code: CodeInvalidRequest, Message: "invalid request: method is required"}); err != nil {
				return fmt.Errorf("mcp: encode response: %w", err)
			}
			continue
		}

		// Handshake methods are answered inline so a request read after them
		// always sees the handshake state they set.
		switch req.Method {
		case "initialize":
			// Some hosts (for example OpenCode) send a discovery initialize
			// probe before their real one. Treat initialize as idempotent so
			// both calls succeed and the host can attach the tools namespace.
			var p struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			if len(req.Params) > 0 {
				if err := json.Unmarshal(req.Params, &p); err != nil {
					if err := writeResponse(req.ID, nil, &Error{Code: CodeInvalidParams, Message: "invalid params: " + err.Error()}); err != nil {
						return fmt.Errorf("mcp: encode response: %w", err)
					}
					continue
				}
			}
			handshaken = true
			if err := writeResponse(req.ID, Initialize(p.ProtocolVersion), nil); err != nil {
				return fmt.Errorf("mcp: encode response: %w", err)
			}
			continue
		case "server/discover":
			handshaken = true
			if err := writeResponse(req.ID, Discover(), nil); err != nil {
				return fmt.Errorf("mcp: encode response: %w", err)
			}
			continue
		}

		if req.Method != "ping" && !handshaken {
			if err := writeResponse(req.ID, nil, &Error{Code: CodeInvalidParams, Message: "initialize required"}); err != nil {
				return fmt.Errorf("mcp: encode response: %w", err)
			}
			continue
		}
		if req.Method != "ping" && s.handler == nil {
			if err := writeResponse(req.ID, nil, &Error{Code: CodeInternalError, Message: "no method handler configured"}); err != nil {
				return fmt.Errorf("mcp: encode response: %w", err)
			}
			continue
		}

		reqCtx, cancel := context.WithCancel(ctx)
		key := requestKey(req.ID)
		inflightMu.Lock()
		inflight[key] = cancel
		inflightMu.Unlock()

		wg.Add(1)
		go func(req Request, reqCtx context.Context, cancel context.CancelFunc, key string) {
			defer wg.Done()
			defer cancel()
			defer func() {
				inflightMu.Lock()
				delete(inflight, key)
				inflightMu.Unlock()
			}()
			result, rpcErr := s.dispatch(reqCtx, req, errOut)
			if err := writeResponse(req.ID, result, rpcErr); err != nil {
				fmt.Fprintf(errOut, "mcp: encode response: %v\n", err)
			}
		}(req, reqCtx, cancel, key)
	}
}

// cancelRequest cancels the in-flight request named by a notifications/cancelled
// params object. The request id is matched by its compact JSON encoding, so a
// numeric id and its string form are not confused.
func (s *Server) cancelRequest(params json.RawMessage, inflight map[string]context.CancelFunc, mu *sync.Mutex) {
	var p struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return
		}
	}
	if len(p.RequestID) == 0 {
		return
	}
	key := requestKey(p.RequestID)
	mu.Lock()
	cancel := inflight[key]
	mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// requestKey canonicalises a JSON-RPC id for matching a request to its
// cancellation notification. Clients echo the id they sent, so the compact
// JSON encoding is enough: a numeric `2` and a string `"2"` stay distinct.
func requestKey(id json.RawMessage) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, id); err != nil {
		return string(bytes.TrimSpace(id))
	}
	return buf.String()
}

// dispatch handles one request in its own goroutine. The deferred recover is
// scoped to this single request so a panic in a handler becomes a -32603 error
// without killing the serve loop. errOut is the serialised diagnostics writer.
func (s *Server) dispatch(ctx context.Context, req Request, errOut io.Writer) (result any, rpcErr *Error) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(errOut, "mcp: panic in method %q: %v\n", req.Method, r)
			result = nil
			rpcErr = &Error{Code: CodeInternalError, Message: "internal error"}
		}
	}()

	switch req.Method {
	case "ping":
		return Ping(), nil
	case "notifications/initialized", "notifications/cancelled":
		return nil, nil
	}
	if s.handler == nil {
		return nil, &Error{Code: CodeInternalError, Message: "no method handler configured"}
	}
	return s.handler.Handle(ctx, req.Method, req.Params)
}
