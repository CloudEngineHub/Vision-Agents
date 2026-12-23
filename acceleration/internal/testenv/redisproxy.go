package testenv

import (
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// RedisProxy is a Redis behind a TCP proxy the test controls: held, every command waits at
// the proxy until it is let go; down, every connection is closed and new ones refused.
// Arrived counts the reads that reached it while held.
type RedisProxy struct {
	Held     atomic.Bool
	Down     atomic.Bool
	Arrived  atomic.Int64
	listener net.Listener
	mu       sync.Mutex
	conns    []net.Conn
}

// NewRedisProxy proxies the Redis at target until the test ends.
func NewRedisProxy(t testing.TB, target string) *RedisProxy {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &RedisProxy{listener: listener}
	t.Cleanup(func() {
		_ = listener.Close()
		p.Stop()
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if p.Down.Load() {
				_ = conn.Close()
				continue
			}
			upstream, err := net.Dial("tcp", target)
			if err != nil {
				_ = conn.Close()
				continue
			}
			p.mu.Lock()
			// Stop may have run since the check above, and would miss this pair.
			if p.Down.Load() {
				p.mu.Unlock()
				_ = conn.Close()
				_ = upstream.Close()
				continue
			}
			p.conns = append(p.conns, conn, upstream)
			p.mu.Unlock()
			go p.pump(upstream, conn)
			go p.pump(conn, upstream)
		}
	}()
	return p
}

// Addr is the address clients dial.
func (p *RedisProxy) Addr() string {
	return p.listener.Addr().String()
}

// pump copies one direction of a connection, waiting while the proxy holds it.
func (p *RedisProxy) pump(to, from net.Conn) {
	defer func() { _ = to.Close() }()
	buf := make([]byte, 32<<10)
	for {
		n, err := from.Read(buf)
		if n > 0 && p.Held.Load() {
			p.Arrived.Add(1)
		}
		for p.Held.Load() && !p.Down.Load() {
			time.Sleep(time.Millisecond)
		}
		if n > 0 && !p.Down.Load() {
			if _, werr := to.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil || p.Down.Load() {
			return
		}
	}
}

// Stop takes Redis away: every connection through the proxy is closed, and every one after.
func (p *RedisProxy) Stop() {
	p.Down.Store(true)
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, conn := range p.conns {
		_ = conn.Close()
	}
	p.conns = nil
}
