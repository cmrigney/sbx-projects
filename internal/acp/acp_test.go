package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

type funcs struct {
	notify  func(string, json.RawMessage)
	request func(context.Context, string, json.RawMessage) (any, error)
}

func (f funcs) Notify(m string, p json.RawMessage) {
	if f.notify != nil {
		f.notify(m, p)
	}
}
func (f funcs) Request(ctx context.Context, m string, p json.RawMessage) (any, error) {
	return f.request(ctx, m, p)
}

func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return c
}

func TestCallsBothWays(t *testing.T) {
	a, b := net.Pipe()
	notes := make(chan string, 10)
	var client *Conn
	ready := make(chan struct{})
	server := NewConn(b, funcs{request: func(ctx context.Context, m string, p json.RawMessage) (any, error) {
		<-ready
		return nil, errors.New("unused")
	}})
	defer server.Close()
	client = NewConn(a, funcs{
		notify: func(m string, _ json.RawMessage) { notes <- m },
		request: func(_ context.Context, m string, p json.RawMessage) (any, error) {
			if m == "fail" {
				return nil, &Error{Code: CodeAuthRequired, Message: "sign in"}
			}
			return json.RawMessage(p), nil
		}})
	defer client.Close()
	close(ready)

	for i := range 5 {
		if err := server.Notify(fmt.Sprint(i), nil); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 5 {
		if got := <-notes; got != fmt.Sprint(i) {
			t.Fatalf("notification %d arrived as %s: they must keep their order", i, got)
		}
	}
	var out map[string]int
	if err := server.Call(ctx(t), "echo", map[string]int{"n": 3}, &out); err != nil || out["n"] != 3 {
		t.Fatalf("out = %v, err = %v", out, err)
	}
	var e *Error
	if err := server.Call(ctx(t), "fail", nil, nil); !errors.As(err, &e) || e.Code != CodeAuthRequired {
		t.Fatalf("err = %v", err)
	}
}

func TestACallEndsWhenTheOtherSideGoesAway(t *testing.T) {
	a, b := net.Pipe()
	c := NewConn(a, funcs{})
	go func() {
		_, _ = bufio.NewReader(b).ReadString('\n')
		b.Close()
	}()
	if err := c.Call(ctx(t), "x", nil, nil); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	<-c.Done()
}

func TestSkipsWhatIsNotAMessage(t *testing.T) {
	a, b := net.Pipe()
	got := make(chan string, 1)
	c := NewConn(a, funcs{notify: func(m string, _ json.RawMessage) { got <- m }})
	defer c.Close()
	go fmt.Fprint(b, "a line of logging\n\n{\"jsonrpc\":\"2.0\",\"method\":\"hi\"}\n")
	select {
	case m := <-got:
		if !strings.Contains(m, "hi") {
			t.Fatal(m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a line of logging stopped the connection")
	}
}
