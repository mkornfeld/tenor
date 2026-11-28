// Package mcpserve serves a run's harness tools over the Model Context Protocol.
//
// A CLI agent (Claude Code, Codex) runs its own agent loop in a subprocess. It
// reaches the tools Tenor owns — the research graph, goals, the message board,
// the proof check — through this server. Each run registers its tool list and
// receives a bearer token; a request carrying that token sees exactly that
// run's tools, which are the same in-process tool values a native agent would
// call, behind the same hooks.
//
// Transport: MCP Streamable HTTP with plain JSON responses. The server offers
// no server-to-client stream (GET answers 405) and keeps no session state, so a
// client may open as many connections as it likes.
package mcpserve

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Tool is one callable tool of a run.
type Tool struct {
	Name        string
	Description string
	InputSchema map[string]any
	// Call runs the tool. The context is the run's context, cancelled when the
	// run ends or the HTTP request is dropped.
	Call func(ctx context.Context, input json.RawMessage) (text string, isError bool)
}

// Run is what one agent run exposes.
type Run struct {
	// Label names the run in logs, for example "task 12 worker intent 40".
	Label string
	// Ctx is the run's context; tool calls derive from it. Nil means Background.
	Ctx   context.Context
	Tools []Tool
}

// ServerName is the name the server reports and the name clients register it
// under, so tools appear to Claude Code as mcp__tenor__<tool>.
const ServerName = "tenor"

// protocolVersions the server accepts, newest first.
var protocolVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// maxBody bounds one request body.
const maxBody = 8 << 20

// Server holds the registered runs.
type Server struct {
	mu   sync.RWMutex
	runs map[string]*Run // token -> run

	ln   net.Listener
	http *http.Server
}

// New returns a server with no runs and no listener.
func New() *Server { return &Server{runs: map[string]*Run{}} }

// Listen starts serving on addr, which must be a loopback address: the tokens
// are the only authentication. Use "127.0.0.1:0" for a free port.
func (s *Server) Listen(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("mcpserve: %s is not a loopback address", addr)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	s.ln = ln
	s.http = &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = s.http.Serve(ln) }()
	return nil
}

// URL is the endpoint clients connect to, or "" before Listen.
func (s *Server) URL() string {
	if s == nil || s.ln == nil {
		return ""
	}
	return "http://" + s.ln.Addr().String() + "/mcp"
}

// Close stops the listener.
func (s *Server) Close() error {
	if s.http == nil {
		return nil
	}
	return s.http.Close()
}

// Register exposes a run and returns its bearer token and a function that
// revokes it. Call release when the run ends.
func (s *Server) Register(run *Run) (token string, release func()) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		panic("mcpserve: no randomness: " + err.Error())
	}
	token = hex.EncodeToString(raw)
	s.mu.Lock()
	s.runs[token] = run
	s.mu.Unlock()
	return token, func() {
		s.mu.Lock()
		delete(s.runs, token)
		s.mu.Unlock()
	}
}

func (s *Server) lookup(r *http.Request) *Run {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ") {
		return nil
	}
	tok := strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	s.mu.RLock()
	defer s.mu.RUnlock()
	for k, run := range s.runs {
		if subtle.ConstantTimeCompare([]byte(k), []byte(tok)) == 1 {
			return run
		}
	}
	return nil
}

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

// ServeHTTP implements the Streamable HTTP endpoint.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/mcp" {
		http.NotFound(w, r)
		return
	}
	run := s.lookup(r)
	if run == nil {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unknown or expired run token", http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodPost:
	case http.MethodDelete:
		w.WriteHeader(http.StatusOK) // session end: nothing to release
		return
	default:
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "this server offers no event stream", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		http.Error(w, "request body unreadable or too large", http.StatusBadRequest)
		return
	}
	trimmed := strings.TrimSpace(string(body))
	if strings.HasPrefix(trimmed, "[") {
		var batch []rpcRequest
		if err := json.Unmarshal(body, &batch); err != nil || len(batch) == 0 {
			writeJSON(w, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}})
			return
		}
		var out []rpcResponse
		for _, req := range batch {
			if resp, ok := s.handle(r.Context(), run, req); ok {
				out = append(out, resp)
			}
		}
		if len(out) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeJSON(w, out)
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}})
		return
	}
	resp, ok := s.handle(r.Context(), run, req)
	if !ok {
		w.WriteHeader(http.StatusAccepted) // a notification or a response: no body
		return
	}
	writeJSON(w, resp)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// handle answers one message. ok is false for a notification, which gets no
// response.
func (s *Server) handle(reqCtx context.Context, run *Run, req rpcRequest) (rpcResponse, bool) {
	isNotification := len(req.ID) == 0 || string(req.ID) == "null"
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		version := protocolVersions[0]
		for _, v := range protocolVersions {
			if v == p.ProtocolVersion {
				version = v
			}
		}
		resp.Result = map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": ServerName, "version": "1"},
			"instructions":    "Tools of the Tenor research harness for this run: the shared research graph, goals and checks. Results recorded through these tools are the only ones the rest of the team sees.",
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		tools := make([]map[string]any, 0, len(run.Tools))
		for _, t := range run.Tools {
			schema := t.InputSchema
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			tools = append(tools, map[string]any{"name": t.Name, "description": t.Description, "inputSchema": schema})
		}
		resp.Result = map[string]any{"tools": tools}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || p.Name == "" {
			resp.Error = &rpcError{-32602, "tools/call needs a tool name"}
			break
		}
		var tool *Tool
		for i := range run.Tools {
			if run.Tools[i].Name == p.Name {
				tool = &run.Tools[i]
				break
			}
		}
		if tool == nil {
			resp.Error = &rpcError{-32602, "unknown tool: " + p.Name}
			break
		}
		if len(p.Arguments) == 0 || string(p.Arguments) == "null" {
			p.Arguments = json.RawMessage("{}")
		}
		text, isErr := callTool(reqCtx, run, tool, p.Arguments)
		resp.Result = map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": isErr,
		}
	case "resources/list":
		resp.Result = map[string]any{"resources": []any{}}
	case "resources/templates/list":
		resp.Result = map[string]any{"resourceTemplates": []any{}}
	case "prompts/list":
		resp.Result = map[string]any{"prompts": []any{}}
	default:
		if isNotification {
			return resp, false // notifications/initialized, notifications/cancelled, ...
		}
		resp.Error = &rpcError{-32601, "method not found: " + req.Method}
	}
	if isNotification {
		return resp, false
	}
	return resp, true
}

// callTool runs a tool under a context that ends with the run or with the
// request, whichever is first, and turns a panic into a tool error.
func callTool(reqCtx context.Context, run *Run, tool *Tool, input json.RawMessage) (text string, isErr bool) {
	base := run.Ctx
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base)
	defer cancel()
	stop := context.AfterFunc(reqCtx, cancel)
	defer stop()
	defer func() {
		if r := recover(); r != nil {
			text, isErr = fmt.Sprintf("internal error in tool %s: %v", tool.Name, r), true
		}
	}()
	return tool.Call(ctx, input)
}
