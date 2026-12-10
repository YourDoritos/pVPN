package pvpnmobile

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/sys/unix"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"
)

// ---------------------------------------------------------------------------
// In-process WireGuard tunnel (single Go runtime).
//
// Why not com.wireguard.android:tunnel's GoBackend: that ships its own
// wireguard-go runtime (libwg-go.so) whose exported cgo/runtime symbols
// (crosscall2, x_cgo_*, ...) collide with gomobile's libgojni.so in the
// same process. Verified on device/emulator: wgTurnOn SIGSEGVs after TUN
// establishment when both runtimes are loaded. Proton's app avoids this
// by building API client and tunnel into one Go library; we do the same.
//
// Kotlin owns the Android side (VpnService.Builder, establish(), protect())
// and passes the TUN fd here. This file owns the wireguard-go device.
// ---------------------------------------------------------------------------

// fdTun is a minimal tun.Device backed by the fd from
// VpnService.Builder.establish(). One packet per Read/Write
// (BatchSize 1) — slower than upstream's batched GRO path but correct,
// and it avoids the linux-only tun implementation that does not build
// for GOOS=android.
//
// Read polls the tun fd + a wake pipe instead of blocking in read():
// on Linux, close() from another goroutine does not reliably wake a
// thread blocked in read() on a tun fd, which deadlocks device.Close()
// (it waits for the reader goroutine in stopping.Wait()). Close()
// writes to the wake pipe so Read always returns promptly.
type fdTun struct {
	file   *os.File
	fd     int32
	wakeR  int
	wakeW  int
	mtu    int
	name   string
	events chan tun.Event

	closeOnce sync.Once
	closed    atomic.Bool
}

var errTunClosed = errors.New("tun closed")

func newFdTun(fd int64, mtu int) (*fdTun, error) {
	if err := unix.SetNonblock(int(fd), true); err != nil {
		return nil, err
	}
	var pipeFds [2]int
	if err := unix.Pipe2(pipeFds[:], unix.O_NONBLOCK|unix.O_CLOEXEC); err != nil {
		return nil, err
	}
	r, w := pipeFds[0], pipeFds[1]
	return &fdTun{
		file:   os.NewFile(uintptr(fd), "tun0"),
		fd:     int32(fd),
		wakeR:  r,
		wakeW:  w,
		mtu:    mtu,
		name:   "tun0",
		events: make(chan tun.Event, 5),
	}, nil
}

func (t *fdTun) File() *os.File { return t.file }

func (t *fdTun) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	if len(bufs) == 0 {
		return 0, nil
	}
	for {
		if t.closed.Load() {
			return 0, errTunClosed
		}
		fds := []unix.PollFd{
			{Fd: t.fd, Events: unix.POLLIN},
			{Fd: int32(t.wakeR), Events: unix.POLLIN},
		}
		n, err := unix.Poll(fds, -1)
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			return 0, err
		}
		if n == 0 {
			continue
		}
		if t.closed.Load() || fds[1].Revents&unix.POLLIN != 0 {
			return 0, errTunClosed
		}
		if fds[0].Revents&unix.POLLIN == 0 {
			continue
		}
		m, rerr := t.file.Read(bufs[0][offset:])
		if rerr == unix.EAGAIN {
			continue
		}
		sizes[0] = m
		if m > 0 {
			return 1, rerr
		}
		return 0, rerr
	}
}

func (t *fdTun) Write(bufs [][]byte, offset int) (int, error) {
	if len(bufs) == 0 {
		return 0, nil
	}
	if _, err := t.file.Write(bufs[0][offset:]); err != nil {
		return 0, err
	}
	return 1, nil
}

func (t *fdTun) MTU() (int, error)        { return t.mtu, nil }
func (t *fdTun) Name() (string, error)    { return t.name, nil }
func (t *fdTun) Events() <-chan tun.Event { return t.events }
func (t *fdTun) BatchSize() int           { return 1 }

func (t *fdTun) Close() error {
	var err error
	t.closeOnce.Do(func() {
		t.closed.Store(true)
		_, _ = unix.Write(t.wakeW, []byte{1}) // wake Poll in Read
		_ = unix.Close(t.wakeR)
		_ = unix.Close(t.wakeW)
		err = t.file.Close()
		close(t.events)
	})
	return err
}

// peekingBind wraps the stdlib bind and records the UDP socket fds once
// Open creates them, so Kotlin can VpnService.protect() them (same
// process, plain ints — no JNI callback needed). Without protect(), the
// device's own handshake packets are routed into the TUN and loop.
type peekingBind struct {
	conn.Bind

	mu  sync.Mutex
	fd4 int
	fd6 int
}

func (b *peekingBind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	fns, actual, err := b.Bind.Open(port)
	if err != nil {
		return fns, actual, err
	}
	if peek, ok := b.Bind.(conn.PeekLookAtSocketFd); ok {
		b.mu.Lock()
		if fd, perr := peek.PeekLookAtSocketFd4(); perr == nil {
			b.fd4 = fd
		}
		if fd, perr := peek.PeekLookAtSocketFd6(); perr == nil {
			b.fd6 = fd
		}
		b.mu.Unlock()
	}
	return fns, actual, err
}

func (b *peekingBind) socketFds() (int, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.fd4, b.fd6
}

// StartTunnel brings up a wireguard-go device on tunFd (ownership of the
// fd transfers to Go; it is closed by StopTunnel). Keys are base64 as in
// ConnectConfig output. Returns the usual JSON envelope.
func (c *Client) StartTunnel(privateKeyB64, publicKeyB64, endpoint string, tunFd int64) string {
	// Server switch: replace a running device instead of failing --
	// the Kotlin side establishes the new TUN first, then calls this.
	c.mu.Lock()
	old := c.tunnelDev
	c.tunnelDev, c.tunnelBind = nil, nil
	c.mu.Unlock()
	if old != nil {
		old.Close() // also closes the old TUN fd (owned by the old device)
	}

	tunDev, terr := newFdTun(tunFd, 1420)
	if terr != nil {
		return errJSON(fmt.Errorf("invalid tun fd %d: %w", tunFd, terr))
	}
	bind := &peekingBind{Bind: conn.NewDefaultBind(), fd4: -1, fd6: -1}
	logger := device.NewLogger(device.LogLevelError, "wg: ")
	dev := device.NewDevice(tunDev, bind, logger)

	ipcConf := fmt.Sprintf("private_key=%s\npublic_key=%s\nendpoint=%s\nallowed_ip=0.0.0.0/0\npersistent_keepalive_interval=25\n",
		b64ToHex(privateKeyB64), b64ToHex(publicKeyB64), endpoint)
	if err := dev.IpcSet(ipcConf); err != nil {
		dev.Close()
		return errJSON(fmt.Errorf("configure tunnel: %w", err))
	}
	if err := dev.Up(); err != nil {
		dev.Close()
		return errJSON(fmt.Errorf("start tunnel: %w", err))
	}

	c.mu.Lock()
	c.tunnelDev = dev
	c.tunnelBind = bind
	c.mu.Unlock()
	return okJSON(nil)
}

// StopTunnel tears the device down and closes the TUN fd.
func (c *Client) StopTunnel() string {
	c.mu.Lock()
	dev, bind := c.tunnelDev, c.tunnelBind
	c.tunnelDev, c.tunnelBind = nil, nil
	c.mu.Unlock()
	if dev != nil {
		dev.Close()
	}
	_ = bind
	return okJSON(nil)
}

// TunnelSocketFds returns the UDP socket fds of the running device
// ({fd4, fd6}, -1 until Open has created them) for VpnService.protect().
func (c *Client) TunnelSocketFds() string {
	c.mu.Lock()
	bind := c.tunnelBind
	c.mu.Unlock()
	fd4, fd6 := -1, -1
	if bind != nil {
		fd4, fd6 = bind.socketFds()
	}
	return okJSON(map[string]interface{}{"fd4": fd4, "fd6": fd6})
}

// TunnelStats returns wireguard peer counters via IpcGetOperation.
func (c *Client) TunnelStats() string {
	c.mu.Lock()
	dev := c.tunnelDev
	c.mu.Unlock()
	if dev == nil {
		return errJSON(fmt.Errorf("tunnel not running"))
	}
	var sb strings.Builder
	if err := dev.IpcGetOperation(&sb); err != nil {
		return errJSON(err)
	}
	out := map[string]interface{}{"rx_bytes": int64(0), "tx_bytes": int64(0), "handshake_epoch": int64(0)}
	for _, line := range strings.Split(sb.String(), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		var n int64
		fmt.Sscanf(v, "%d", &n)
		switch k {
		case "rx_bytes":
			out["rx_bytes"] = n
		case "tx_bytes":
			out["tx_bytes"] = n
		case "last_handshake_time_sec":
			out["handshake_epoch"] = n
		}
	}
	return okJSON(out)
}

func b64ToHex(b64 string) string {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return ""
	}
	return hex.EncodeToString(raw)
}
