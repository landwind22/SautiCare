package ari

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"sync"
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

// buffered keeps what the server sends until the client reads it, as TCP does.
type buffered struct {
	net.Conn
	out  chan []byte
	over chan struct{}
	once sync.Once
}

func buffer(c net.Conn) *buffered {
	b := &buffered{Conn: c, out: make(chan []byte, 1000), over: make(chan struct{})}
	go func() {
		for {
			select {
			case <-b.over:
				return
			case p := <-b.out:
				_, _ = c.Write(p)
			}
		}
	}()
	return b
}

func (b *buffered) Write(p []byte) (int, error) {
	select {
	case <-b.over:
		return 0, net.ErrClosed
	case b.out <- bytes.Clone(p):
		return len(p), nil
	}
}

func (b *buffered) Close() error {
	b.once.Do(func() { close(b.over) })
	return b.Conn.Close()
}

func (p *pipes) dial(context.Context, string, string) (net.Conn, error) {
	client, server := net.Pipe()
	p.conns <- buffer(server)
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

// asterisk serves the event stream on network, each connection by serve, to a
// client that hands its events to handle.
func asterisk(t *testing.T, network *pipes, serve func(context.Context, *websocket.Conn), handle func(Event)) (c *Client, stop func()) {
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := websocket.Accept(w, r, nil); err == nil {
			defer func() { _ = c.CloseNow() }()
			serve(context.WithoutCancel(r.Context()), c)
		}
	})}
	go func() { _ = server.Serve(network) }()
	c, err := New(Config{BaseURL: "http://127.0.0.1:8088", User: "sauti", Password: secret(t), App: "sauti-ivr"})
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{DialContext: network.dial}
	c.http = &http.Client{Transport: transport, Timeout: 5 * time.Second}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = c.Events(ctx, handle) }()
	return c, func() {
		cancel()
		<-done
		close(network.conns)
		_ = server.Close()
		transport.CloseIdleConnections()
	}
}

// F-19: the Asterisk host loses power, so its end of the stream is never
// closed. The stream must notice, and connect again when the host is back.
func TestHalfOpenEventStreamIsDetected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := &pipes{conns: make(chan net.Conn)}
		var accepted atomic.Int32
		c, stop := asterisk(t, network, func(ctx context.Context, ws *websocket.Conn) {
			accepted.Add(1)
			_, _, _ = ws.Read(ctx) // reading answers pings, as Asterisk does
		}, func(Event) {})
		defer stop()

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
	})
}

// A handler that is held up (its queue is full, because the database is slow)
// must not cost the stream: Asterisk is there, and the keys that wait in the
// stream would be lost with it. A lost host is still noticed afterwards.
func TestASlowHandlerDoesNotCostTheEventStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		network := &pipes{conns: make(chan net.Conn)}
		var accepted, handled atomic.Int32
		c, stop := asterisk(t, network, func(ctx context.Context, ws *websocket.Conn) {
			accepted.Add(1)
			go func() {
				for range 40 {
					_ = ws.Write(ctx, websocket.MessageText, []byte(`{"type":"ChannelDtmfReceived","digit":"1"}`))
				}
			}()
			_, _, _ = ws.Read(ctx)
		}, func(Event) {
			time.Sleep(pingEvery + pingTimeout) // some end at the moment at which a pong is due
			handled.Add(1)
		})
		defer stop()
		time.Sleep(11 * time.Minute)
		if !c.EventsConnected() || accepted.Load() != 1 || handled.Load() != 40 {
			t.Fatalf("connected %v on connection %d, %d events handled; want the one stream and its 40 events", c.EventsConnected(), accepted.Load(), handled.Load())
		}
		network.down.Store(true)
		time.Sleep(20 * time.Second)
		if c.EventsConnected() {
			t.Fatal("the stream still counts as connected 20 s after its host was lost")
		}
		network.down.Store(false)
	})
}
