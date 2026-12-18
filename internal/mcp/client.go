// Package mcp is the client half of the Model Context Protocol, over stdio:
// start a server program, shake hands, list its tools and call them. It is
// what alpaca uses to reach bangboo, the program that gives the model a
// computer of its own.
//
// It is the protocol's small core, written out rather than taken from an
// SDK, the way bangboo writes its server half: newline-delimited JSON-RPC,
// initialize, tools/list, tools/call and cancellation.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// protocolVersion is the version asked for; the server answers with the
// one it speaks.
const protocolVersion = "2025-06-18"

// Tool is one tool a server offers.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

// Content is one piece of a tool's answer: text, or an image as base64.
type Content struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MIMEType string `json:"mimeType,omitempty"`
}

// Result is a tool's whole answer. IsError marks a call the tool could not
// do; its text says why.
type Result struct {
	Content []Content `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

// Text is the answer's text parts, joined.
func (r Result) Text() string {
	var parts []string
	for _, c := range r.Content {
		if c.Type == "text" && c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

type request struct {
	JSONRPC string `json:"jsonrpc"`
	ID      *int64 `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type response struct {
	ID     *int64          `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// Client is one running server.
type Client struct {
	// Instructions is what the server says about itself on connecting.
	Instructions string

	cmd   *exec.Cmd
	stdin io.WriteCloser

	writeMu sync.Mutex
	mu      sync.Mutex
	nextID  int64
	waiting map[int64]chan response
	done    chan struct{} // closed when the server's output ends
	exitErr error

	stderr *tail
}

// Start runs command with args and shakes hands with it. env, when not
// nil, is the server's whole environment. ctx bounds only the handshake;
// the server runs until Close.
func Start(ctx context.Context, command string, args, env []string) (*Client, error) {
	cmd := exec.Command(command, args...)
	if env != nil {
		cmd.Env = env
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	c := &Client{cmd: cmd, stdin: stdin, waiting: map[int64]chan response{}, done: make(chan struct{}), stderr: &tail{max: 4 << 10}}
	cmd.Stderr = c.stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go c.read(stdout)

	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
		Instructions    string `json:"instructions"`
	}
	if err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "alpaca", "version": "1"},
	}, &init); err != nil {
		c.Close()
		return nil, fmt.Errorf("%s did not start as an MCP server: %w", command, err)
	}
	c.Instructions = init.Instructions
	if err := c.notify("notifications/initialized", nil); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// Tools lists the server's tools.
func (c *Client) Tools(ctx context.Context) ([]Tool, error) {
	var out struct {
		Tools []Tool `json:"tools"`
	}
	if err := c.call(ctx, "tools/list", map[string]any{}, &out); err != nil {
		return nil, err
	}
	return out.Tools, nil
}

// Call runs a tool. A tool that fails comes back as a Result marked IsError;
// an error here means the call never got an answer.
func (c *Client) Call(ctx context.Context, name string, args any) (Result, error) {
	if args == nil {
		args = map[string]any{}
	}
	var res Result
	err := c.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, &res)
	return res, err
}

// Close ends the server: its input is closed, which is how a stdio server
// is told to stop, and it is killed if it has not gone within two seconds.
func (c *Client) Close() error {
	_ = c.stdin.Close()
	select {
	case <-c.done:
	case <-time.After(2 * time.Second):
		_ = c.cmd.Process.Kill()
		<-c.done
	}
	return nil
}

// Alive reports whether the server is still running.
func (c *Client) Alive() bool {
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}

// call sends a request and waits for its answer, telling the server to give
// up on it if ctx ends first.
func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan response, 1)
	c.waiting[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.waiting, id)
		c.mu.Unlock()
	}()

	if err := c.send(request{JSONRPC: "2.0", ID: &id, Method: method, Params: params}); err != nil {
		return err
	}
	select {
	case resp := <-ch:
		if resp.Error != nil {
			return fmt.Errorf("%s: %s", method, resp.Error.Message)
		}
		if out == nil || len(resp.Result) == 0 {
			return nil
		}
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return fmt.Errorf("%s: unreadable answer: %v", method, err)
		}
		return nil
	case <-ctx.Done():
		_ = c.notify("notifications/cancelled", map[string]any{"requestId": id, "reason": "stopped"})
		return ctx.Err()
	case <-c.done:
		return c.gone()
	}
}

func (c *Client) notify(method string, params any) error {
	return c.send(request{JSONRPC: "2.0", Method: method, Params: params})
}

func (c *Client) send(r request) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.stdin.Write(append(b, '\n')); err != nil {
		select {
		case <-c.done:
			return c.gone()
		default:
		}
		return err
	}
	return nil
}

// read hands each answer to the call waiting for it. Requests and
// notifications from the server are not needed here and are dropped.
func (c *Client) read(stdout io.Reader) {
	defer close(c.done)
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 1<<20), 64<<20) // screenshots arrive as base64
	for sc.Scan() {
		var resp response
		if err := json.Unmarshal(sc.Bytes(), &resp); err != nil || resp.ID == nil || resp.Method != "" {
			continue
		}
		c.mu.Lock()
		ch := c.waiting[*resp.ID]
		c.mu.Unlock()
		if ch != nil {
			ch <- resp
		}
	}
	if err := sc.Err(); err != nil {
		c.exitErr = err
	}
	// Waiting also finishes copying what it printed to stderr, which gone
	// quotes.
	if err := c.cmd.Wait(); err != nil && c.exitErr == nil {
		c.exitErr = err
	}
}

// gone explains a server that stopped, with the end of what it printed.
func (c *Client) gone() error {
	msg := "the MCP server stopped"
	if c.exitErr != nil {
		msg += ": " + c.exitErr.Error()
	}
	if s := strings.TrimSpace(c.stderr.String()); s != "" {
		msg += ": " + s
	}
	return errors.New(msg)
}

// tail keeps the last max bytes written to it.
type tail struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
