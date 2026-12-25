// Package acp speaks the Agent Client Protocol, version 1: JSON-RPC 2.0
// with one message per line, over an agent's stdin and stdout.
package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"
)

// Version is the protocol version this package was written against.
const Version = 1

// Error codes agents and clients answer with.
const (
	CodeAuthRequired   = -32000
	CodeNotFound       = -32002
	CodeInvalidParams  = -32602
	CodeMethodNotFound = -32601
	CodeInternal       = -32603
)

// Error is a JSON-RPC error.
type Error struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *Error) Error() string { return e.Message }

// ErrClosed is returned for calls the agent can no longer answer.
var ErrClosed = errors.New("the agent closed the connection")

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// Handler answers what the other side sends.
type Handler interface {
	// Notify handles a notification. Notifications are handled one at a
	// time, in the order they arrive, before any later response.
	Notify(method string, params json.RawMessage)
	// Request answers a request. Each runs on its own goroutine, with a
	// context that ends with the connection.
	Request(ctx context.Context, method string, params json.RawMessage) (any, error)
}

// Conn is one side of a connection.
type Conn struct {
	rwc    io.ReadWriteCloser
	h      Handler
	ctx    context.Context
	cancel context.CancelFunc

	wmu sync.Mutex

	mu      sync.Mutex
	next    int64
	waiting map[string]chan message
	closed  bool
	// err is why the connection ended.
	err error
}

// NewConn starts reading from rwc. Closing the connection closes it.
func NewConn(rwc io.ReadWriteCloser, h Handler) *Conn {
	ctx, cancel := context.WithCancel(context.Background())
	c := &Conn{rwc: rwc, h: h, ctx: ctx, cancel: cancel, waiting: map[string]chan message{}}
	go c.read()
	return c
}

// Done is closed once the connection has ended.
func (c *Conn) Done() <-chan struct{} { return c.ctx.Done() }

func (c *Conn) Close() error { return c.end(ErrClosed) }

func (c *Conn) end(why error) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed, c.err = true, why
	for id, ch := range c.waiting {
		delete(c.waiting, id)
		close(ch)
	}
	c.mu.Unlock()
	c.cancel()
	return c.rwc.Close()
}

// Err is why the connection ended, or nil while it is open.
func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *Conn) read() {
	r := bufio.NewReaderSize(c.rwc, 64<<10)
	for {
		// Not a Scanner: a tool's output can make a line of any length.
		line, err := r.ReadBytes('\n')
		if len(line) > 1 {
			var m message
			if jerr := json.Unmarshal(line, &m); jerr != nil {
				slog.Debug("acp: skipped a line that isn't JSON", "bytes", len(line))
			} else {
				c.dispatch(m)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) {
				err = ErrClosed
			}
			_ = c.end(err)
			return
		}
	}
}

func (c *Conn) dispatch(m message) {
	hasID := len(m.ID) > 0 && string(m.ID) != "null"
	switch {
	case m.Method != "" && !hasID:
		c.h.Notify(m.Method, m.Params)
	case m.Method != "":
		go func() {
			res, err := c.h.Request(c.ctx, m.Method, m.Params)
			out := message{ID: m.ID}
			if err != nil {
				var e *Error
				if !errors.As(err, &e) {
					e = &Error{Code: CodeInternal, Message: err.Error()}
				}
				out.Error = e
			} else if out.Result, err = json.Marshal(res); err != nil {
				out.Result, out.Error = nil, &Error{Code: CodeInternal, Message: err.Error()}
			}
			_ = c.write(out)
		}()
	case hasID:
		c.mu.Lock()
		ch := c.waiting[string(m.ID)]
		delete(c.waiting, string(m.ID))
		c.mu.Unlock()
		if ch != nil {
			ch <- m
		}
	}
}

func (c *Conn) write(m message) error {
	m.JSONRPC = "2.0"
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = c.rwc.Write(append(b, '\n'))
	return err
}

// Call sends a request and decodes its result into out, which may be nil.
func (c *Conn) Call(ctx context.Context, method string, params, out any) error {
	p, err := json.Marshal(params)
	if err != nil {
		return err
	}
	ch := make(chan message, 1)
	c.mu.Lock()
	if c.closed {
		defer c.mu.Unlock()
		return c.err
	}
	c.next++
	id := fmt.Sprint(c.next)
	c.waiting[id] = ch
	c.mu.Unlock()
	if err := c.write(message{ID: json.RawMessage(id), Method: method, Params: p}); err != nil {
		c.mu.Lock()
		delete(c.waiting, id)
		c.mu.Unlock()
		// The read side may still say why the agent ended.
		select {
		case <-c.Done():
			return c.Err()
		case <-time.After(time.Second):
			return err
		}
	}
	select {
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.waiting, id)
		c.mu.Unlock()
		return ctx.Err()
	case m, ok := <-ch:
		if !ok {
			return c.Err()
		}
		if m.Error != nil {
			return m.Error
		}
		if out == nil || len(m.Result) == 0 {
			return nil
		}
		return json.Unmarshal(m.Result, out)
	}
}

// Notify sends a notification.
func (c *Conn) Notify(method string, params any) error {
	p, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return c.write(message{Method: method, Params: p})
}
