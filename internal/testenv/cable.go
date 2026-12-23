package testenv

import (
	"context"
	"io"
	"net"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// Cable is a line between two programs that can be cut.
type Cable struct {
	listener net.Listener
	target   string

	mu   sync.Mutex
	cut  bool
	open map[net.Conn]bool
}

// NewCable listens on a port of its own and passes everything on to the target.
func NewCable(t *testing.T, target string) *Cable {
	t.Helper()
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	c := &Cable{listener: listener, target: target, open: map[net.Conn]bool{}}
	go c.run(t.Context())
	t.Cleanup(func() {
		_ = listener.Close()
		c.Cut()
	})
	return c
}

func (c *Cable) Addr() string { return c.listener.Addr().String() }

// Cut ends every connection and lets no new one through.
func (c *Cable) Cut() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cut = true
	for conn := range c.open {
		_ = conn.Close()
	}
	clear(c.open)
}

func (c *Cable) Mend() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cut = false
}

func (c *Cable) run(ctx context.Context) {
	for {
		near, err := c.listener.Accept()
		if err != nil {
			return
		}
		go func() {
			far, err := new(net.Dialer).DialContext(ctx, "tcp", c.target)
			if err != nil {
				_ = near.Close()
				return
			}
			if !c.keep(near, far) {
				return
			}
			go c.copy(near, far)
			c.copy(far, near)
		}()
	}
}

func (c *Cable) keep(conns ...net.Conn) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, conn := range conns {
		if c.cut {
			_ = conn.Close()
		} else {
			c.open[conn] = true
		}
	}
	return !c.cut
}

func (c *Cable) copy(to, from net.Conn) {
	_, _ = io.Copy(to, from)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, conn := range []net.Conn{to, from} {
		_ = conn.Close()
		delete(c.open, conn)
	}
}
