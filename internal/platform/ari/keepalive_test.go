package ari

import (
	"context"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
)

// pipes is a network in memory: dial gives the server the other end. While
// down is set, whatever the client sends is lost and nobody tells it.
type pipes struct {
	conns chan net.Conn
	down  atomic.Bool
}

type pipe struct {
	net.Conn
	down *atomic.Bool
}

func (p pipe) Write(b []byte) (int, error) {
	if p.down.Load() {
		return len(b), nil
	}
	return p.Conn.Write(b)
}

func (p *pipes) dial(context.Context, string, string) (net.Conn, error) {
	client, server := net.Pipe()
	p.conns <- server
	return pipe{client, &p.down}, nil
}

func (p *pipes) Accept() (net.Conn, error) {
	c, ok := <-p.conns
	if !ok {
		return nil, net.ErrClosed
	}
	return c, nil
}
func (p *pipes) Close() error   { return nil }
func (p *pipes) Addr() net.Addr { return &net.TCPAddr{} }

// F-19: the Asterisk host loses power, so its end of the stream is never
// closed. The stream must notice, and connect again when the host is back.
func TestHalfOpenEventStreamIsDetected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := &pipes{conns: make(chan net.Conn)}
		var accepted atomic.Int32
		asterisk := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			accepted.Add(1)
			_, _, _ = c.Read(context.WithoutCancel(r.Context())) // reading answers pings, as Asterisk does
		})}
		go func() { _ = asterisk.Serve(network) }()
		c, err := New(Config{BaseURL: "http://127.0.0.1:8088", User: "sauti", Password: secret(t), App: "sauti-ivr"})
		if err != nil {
			t.Fatal(err)
		}
		transport := &http.Transport{DialContext: network.dial}
		c.http = &http.Client{Transport: transport, Timeout: 5 * time.Second}
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); _ = c.Events(ctx, func(Event) {}) }()

		time.Sleep(10 * time.Minute)
		if !c.EventsConnected() || accepted.Load() != 1 {
			t.Fatalf("connected %v on connection %d; want a healthy, silent stream kept", c.EventsConnected(), accepted.Load())
		}
		network.down.Store(true)
		time.Sleep(20 * time.Second)
		if c.EventsConnected() {
			t.Fatal("the stream still counts as connected 20 s after its host was lost")
		}
		network.down.Store(false)
		time.Sleep(time.Minute)
		if !c.EventsConnected() || accepted.Load() != 2 {
			t.Fatalf("connected %v on connection %d; want a second connection", c.EventsConnected(), accepted.Load())
		}
		stop()
		<-done
		close(network.conns)
		_ = asterisk.Close()
		transport.CloseIdleConnections()
	})
}
