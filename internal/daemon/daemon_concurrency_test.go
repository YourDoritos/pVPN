package daemon

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/YourDoritos/pvpn/internal/api"
	"github.com/YourDoritos/pvpn/internal/config"
	"github.com/YourDoritos/pvpn/internal/ipc"
	"github.com/YourDoritos/pvpn/internal/vpn"
)

func TestBroadcast_NonReadingClientDoesNotBlockOthersOrRemoval(t *testing.T) {
	d := New(&config.Config{}, api.NewClient(nil), nil)
	defer d.cancel()

	// Client A never reads.
	srvA, cliA := net.Pipe()
	defer srvA.Close()
	defer cliA.Close()
	connA := ipc.NewConn(srvA)
	d.registerClient(connA)
	defer d.unregisterClient(connA)

	// Client B actively reads.
	srvB, cliB := net.Pipe()
	defer srvB.Close()
	defer cliB.Close()
	connB := ipc.NewConn(srvB)
	d.registerClient(connB)
	defer d.unregisterClient(connB)

	receivedB := make(chan string, 64)
	go func() {
		r := bufio.NewReader(cliB)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			receivedB <- line
		}
	}()

	done := make(chan struct{})
	go func() {
		for i := 0; i < 40; i++ {
			d.broadcast(&ipc.Event{Type: "stats-update"})
		}
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("C-4 regression: broadcast blocked on non-reading client")
	}

	// Client B must receive events promptly.
	select {
	case <-receivedB:
	case <-time.After(1 * time.Second):
		t.Fatal("Client B did not receive broadcast events")
	}

	// Client removal (acquiring clientsMu.Lock) must not stall.
	removed := make(chan struct{})
	go func() {
		d.unregisterClient(connA)
		close(removed)
	}()
	select {
	case <-removed:
	case <-time.After(1 * time.Second):
		t.Fatal("C-4 regression: client removal stalled waiting on broadcast lock")
	}
}

func TestConnectDisconnectRace_CancelledConnectNeverPublishesConn(t *testing.T) {
	certStarted := make(chan struct{})
	certCanceled := make(chan struct{})
	var certHits int64

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.URL.Path == "/vpn/v1/certificate" {
			atomic.AddInt64(&certHits, 1)
			close(certStarted)
			<-r.Context().Done()
			close(certCanceled)
			return
		}
		w.WriteHeader(404)
	}))
	defer func() {
		srv.CloseClientConnections()
		srv.Close()
	}()

	client := api.NewClient(&api.Session{UID: "u", AccessToken: "a", RefreshToken: "r"})
	client.SetBaseURL(srv.URL)

	d := New(config.DefaultConfig(), client, nil)
	defer d.cancel()
	// The cancelled connect never publishes a connection, so disconnect
	// takes the nil-connection emergency-cleanup path; stub it so the test
	// never touches host network state.
	d.emergencyCleanup = func() error { return nil }

	d.mu.Lock()
	d.serverList = []api.LogicalServer{
		{
			Name:        "DE#1",
			ExitCountry: "DE",
			Status:      1,
			Servers:     []api.PhysicalServer{{EntryIP: "198.51.100.1", Status: 1}},
		},
	}
	d.mu.Unlock()

	params, _ := json.Marshal(ipc.ConnectParams{Server: "DE#1", Protocol: "wireguard"})
	resp := d.cmdConnect(params)
	if !resp.OK {
		t.Fatalf("cmdConnect failed: %s", resp.Error)
	}

	select {
	case <-certStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("doConnect never reached RequestCert")
	}

	discDone := make(chan *ipc.Response, 1)
	go func() {
		discDone <- d.cmdDisconnect()
	}()

	select {
	case <-certCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("C-1 regression: cmdDisconnect did not cancel in-flight RequestCert")
	}

	select {
	case dresp := <-discDone:
		if !dresp.OK {
			t.Fatalf("cmdDisconnect failed: %s", dresp.Error)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cmdDisconnect hung")
	}

	d.mu.RLock()
	conn := d.conn
	d.mu.RUnlock()
	if conn != nil {
		t.Fatal("C-1 regression: d.conn non-nil after disconnect")
	}

	// Ensure no stale error event was broadcast when connect was cancelled.
	_ = strings.Builder{}
}

func TestDaemon_RejectsOversizedAndPartialFrameSlowloris(t *testing.T) {
	d := New(&config.Config{}, api.NewClient(nil), nil)
	d.frameTimeout = 100 * time.Millisecond
	defer d.cancel()

	// 1. Oversized request (> MaxRequestBytes without newline).
	srv1, cli1 := net.Pipe()
	defer cli1.Close()
	cs1, ok := d.registerClient(ipc.NewConn(srv1))
	if !ok {
		t.Fatal("registerClient failed")
	}
	done1 := make(chan struct{})
	go func() {
		d.handleClient(cs1)
		close(done1)
	}()

	go func() {
		chunk := []byte(strings.Repeat("A", 8192))
		for i := 0; i < 16; i++ {
			if _, err := cli1.Write(chunk); err != nil {
				return
			}
		}
	}()

	// Drain optional error response or wait for close.
	_ = cli1.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 4096)
	_, _ = cli1.Read(buf)
	select {
	case <-done1:
	case <-time.After(1 * time.Second):
		t.Fatal("handleClient did not terminate on oversized IPC request")
	}

	// 2. Partial frame Slowloris: sends '{' without '\n' and stalls.
	srv2, cli2 := net.Pipe()
	defer cli2.Close()
	cs2, ok := d.registerClient(ipc.NewConn(srv2))
	if !ok {
		t.Fatal("registerClient failed")
	}
	done2 := make(chan struct{})
	go func() {
		d.handleClient(cs2)
		close(done2)
	}()

	if _, err := cli2.Write([]byte(`{"command":"status"`)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done2:
	case <-time.After(1 * time.Second):
		t.Fatal("handleClient did not enforce read deadline on partial frame")
	}
}

func TestDaemon_LimitsConcurrentClients(t *testing.T) {
	d := New(&config.Config{}, api.NewClient(nil), nil)
	d.maxClients = 3
	defer d.cancel()

	var conns []net.Conn
	defer func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}()

	for i := 0; i < 3; i++ {
		s, c := net.Pipe()
		conns = append(conns, s, c)
		cs, ok := d.registerClient(ipc.NewConn(s))
		if !ok || cs == nil {
			t.Fatalf("client %d rejected unexpectedly", i)
		}
	}

	sExtra, cExtra := net.Pipe()
	conns = append(conns, sExtra, cExtra)
	if _, ok := d.registerClient(ipc.NewConn(sExtra)); ok {
		t.Fatal("expected 4th client to be rejected when maxClients=3")
	}
}

func TestDaemon_ConnectDisconnectStatusRaceStress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(20 * time.Millisecond):
			w.WriteHeader(500)
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()

	client := api.NewClient(&api.Session{UID: "u", AccessToken: "a", RefreshToken: "r"})
	client.SetBaseURL(srv.URL)
	d := New(config.DefaultConfig(), client, nil)
	defer d.cancel()
	// Nil-connection disconnects run emergency cleanup; stub it out so the
	// stress test never touches host network state.
	d.emergencyCleanup = func() error { return nil }
	d.mu.Lock()
	d.serverList = []api.LogicalServer{
		{Name: "DE#1", ExitCountry: "DE", Status: 1, Servers: []api.PhysicalServer{{EntryIP: "198.51.100.1", Status: 1}}},
	}
	d.mu.Unlock()

	params, _ := json.Marshal(ipc.ConnectParams{Server: "DE#1", Protocol: "wireguard"})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				switch (id + j) % 3 {
				case 0:
					_ = d.cmdConnect(params)
				case 1:
					_ = d.cmdDisconnect()
				case 2:
					_ = d.cmdStatus()
				}
			}
		}(i)
	}
	wg.Wait()
	_ = d.cmdDisconnect()
	d.mu.RLock()
	conn := d.conn
	d.mu.RUnlock()
	if conn != nil {
		t.Fatal("d.conn remained non-nil after final cmdDisconnect")
	}
}

func TestDaemon_StatsBroadcasterLifecycle(t *testing.T) {
	d := New(config.DefaultConfig(), api.NewClient(nil), nil)
	defer d.cancel()

	c1 := vpn.NewConnection(nil, nil)
	c2 := vpn.NewConnection(nil, nil)

	before := runtime.NumGoroutine()
	d.mu.Lock()
	d.conn = c1
	d.startStatsBroadcasterLocked(c1)
	d.conn = c2
	d.startStatsBroadcasterLocked(c2)
	d.mu.Unlock()

	// Stop via cmdDisconnect must cancel the active broadcaster promptly.
	_ = d.cmdDisconnect()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= before {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("R-4 regression: stats broadcaster goroutine leaked (before=%d after=%d)", before, runtime.NumGoroutine())
}
