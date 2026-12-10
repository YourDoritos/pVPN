package ipc

import (
	"bufio"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// TestClientSetEventHandlerNoRace exercises installing the event handler
// while the read loop is already delivering events. Run with -race.
func TestClientSetEventHandlerNoRace(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "ipc.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	defer ln.Close()

	stop := make(chan struct{})
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := conn.Write([]byte(`{"type":"ping"}` + "\n")); err != nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()

	client, err := DialPath(sock)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()

	var count atomic.Int64
	client.SetEventHandler(func(*Event) { count.Add(1) })

	deadline := time.Now().Add(2 * time.Second)
	for count.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if count.Load() == 0 {
		t.Fatal("event handler never received an event")
	}

	close(stop)
	<-serverDone

	select {
	case <-client.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("Done channel did not close after the server went away")
	}
}

func TestClientDisconnectAckAndProtocolError(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "ipc.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix sockets unavailable: %v", err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		for i := 0; i < 2; i++ {
			if _, err := r.ReadString('\n'); err != nil {
				return
			}
			if i == 0 {
				_, _ = conn.Write([]byte(`{"ok":true,"data":{"action":"disconnect","state":"Disconnected"}}` + "\n"))
			} else {
				_, _ = conn.Write([]byte(`{"ok":false,"code":"not_authenticated","error":"not authenticated"}` + "\n"))
			}
		}
	}()

	client, err := DialPath(sock)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()

	ack, err := client.DisconnectAck()
	if err != nil {
		t.Fatalf("disconnect: %v", err)
	}
	if ack.Action != "disconnect" || ack.State != "Disconnected" {
		t.Fatalf("unexpected ack: %+v", ack)
	}

	err = client.Login("u", "p", "")
	if err == nil {
		t.Fatal("expected login error")
	}
	if got := ErrorCode(err); got != CodeNotAuthenticated {
		t.Fatalf("code = %q, want %q", got, CodeNotAuthenticated)
	}
}
