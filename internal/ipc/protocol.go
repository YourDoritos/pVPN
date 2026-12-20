package ipc

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

const (
	SocketPath = "/run/pvpn/pvpn.sock"

	// Stable, machine-readable error codes carried in Response.Code.
	// Clients should branch on these instead of parsing Response.Error.
	CodeDaemonUnavailable = "daemon_unavailable"
	CodeNotAuthenticated  = "not_authenticated"
	CodeLoginRequired     = "login_required"
	CodeTwoFARequired     = "two_fa_required"
	CodeNoServers         = "no_servers"
	CodeConnectFailed     = "connect_failed"
	CodeDisconnectFailed  = "disconnect_failed"
	CodeInvalidParams     = "invalid_params"
	CodeUnknownCommand    = "unknown_command"
	CodeRuntimeError      = "runtime_error"

	// MaxRequestBytes bounds incoming client->daemon IPC requests so a client
	// cannot exhaust daemon memory with an unterminated or oversized line.
	MaxRequestBytes = 64 * 1024 // 64 KiB

	// MaxResponseBytes bounds daemon->client messages (including the ~18k-entry
	// server list response).
	MaxResponseBytes = 32 * 1024 * 1024 // 32 MiB
)

var ErrMessageTooLarge = errors.New("ipc message exceeds size limit")

// Request is a command from client to daemon.
type Request struct {
	Command string          `json:"command"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response is a reply from daemon to client.
type Response struct {
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data,omitempty"`
	Error string          `json:"error,omitempty"`
	// Code is a stable machine-readable error identifier (see Code*).
	// Empty on older daemons; clients must fall back to Error.
	Code string `json:"code,omitempty"`
}

// ProtocolError is returned by the IPC client when the daemon answers
// with OK=false. It preserves the daemon's stable Code so callers can
// branch without parsing the human-readable message.
type ProtocolError struct {
	Code    string
	Message string
}

func (e *ProtocolError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}

// ErrorCode returns the stable code carried by a ProtocolError, or ""
// when err did not originate from the daemon.
func ErrorCode(err error) string {
	var pe *ProtocolError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

// Event is a push notification from daemon to client.
type Event struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
}

// --- Command parameter types ---

type LoginParams struct {
	Username string `json:"username"`
	Password string `json:"password"`
	TwoFA    string `json:"two_fa,omitempty"`
}

type ConnectParams struct {
	Server   string `json:"server"`             // server name, country code, or "fastest"
	Protocol string `json:"protocol,omitempty"` // "smart", "wireguard", "stealth"
	Profile  string `json:"profile,omitempty"`  // named config profile; empty uses default_profile
}

type SettingsSetParams struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// --- Response data types ---

type StatusData struct {
	State         string `json:"state"`
	Server        string `json:"server,omitempty"`
	ServerIP      string `json:"server_ip,omitempty"`
	Country       string `json:"country,omitempty"`
	EntryCountry  string `json:"entry_country,omitempty"`
	Protocol      string `json:"protocol,omitempty"`
	Duration      int64  `json:"duration_sec,omitempty"` // seconds connected
	RxBytes       int64  `json:"rx_bytes,omitempty"`
	TxBytes       int64  `json:"tx_bytes,omitempty"`
	Handshake     int64  `json:"handshake_epoch,omitempty"`
	ForwardedPort uint16 `json:"forwarded_port,omitempty"`
	// ForwardedProto is what the mapping actually covers ("TCP+UDP" or
	// "UDP"). Empty when there is no live mapping. The UI must not claim
	// a protocol the gateway did not grant.
	ForwardedProto string `json:"forwarded_proto,omitempty"`
	Username       string `json:"username,omitempty"`
	PlanName       string `json:"plan_name,omitempty"`
	// Appended fields keep the existing wire order stable for the
	// golden protocol tests. All are optional and omitted when empty.
	City        string `json:"city,omitempty"`
	ConnectedAt string `json:"connected_at,omitempty"` // RFC3339 UTC
	LastError   string `json:"last_error,omitempty"`
	// RetryPending/RetryInSec report the daemon's auto-connect
	// supervisor: a connect is owed and will be retried in roughly
	// RetryInSec seconds. BlockedByKillSwitch means the kill switch
	// is engaged (by config intent) while no tunnel is up, so plain
	// traffic is being held — the wedged-boot state, now visible
	// instead of a bare Disconnected. Appended + omitempty so older
	// clients/daemons interoperate unchanged.
	RetryPending        bool  `json:"retry_pending,omitempty"`
	RetryInSec          int64 `json:"retry_in_sec,omitempty"`
	BlockedByKillSwitch bool  `json:"blocked_by_killswitch,omitempty"`
	// Profile is the named profile the live connection was built with
	// ("" = none / not connected). Appended + omitempty.
	Profile string `json:"profile,omitempty"`
}

// ConnectAck is returned by the daemon as soon as a connect request has
// been accepted. The tunnel is brought up asynchronously; callers should
// poll "status" (or subscribe to events) for the final state.
type ConnectAck struct {
	Action       string `json:"action"`
	State        string `json:"state"`
	Server       string `json:"server"`
	Country      string `json:"country,omitempty"`
	EntryCountry string `json:"entry_country,omitempty"`
	Protocol     string `json:"protocol,omitempty"`
}

// DisconnectAck is returned by the daemon after a disconnect request
// has been processed.
type DisconnectAck struct {
	Action string `json:"action"`
	State  string `json:"state"`
}

// DaemonInfo describes the daemon process and its live configuration.
type DaemonInfo struct {
	SocketPath    string `json:"socket_path"`
	Reachable     bool   `json:"reachable"`
	Authenticated bool   `json:"authenticated"`
	KillSwitch    bool   `json:"killswitch"`
	UptimeSec     int64  `json:"uptime_sec"`
	Version       string `json:"version,omitempty"`
}

type ServerEntry struct {
	Name     string `json:"name"`
	Country  string `json:"country"`
	City     string `json:"city,omitempty"`
	Load     int    `json:"load"`
	Tier     int    `json:"tier"`
	Features int    `json:"features"`
	Online   bool   `json:"online"`
}

type ServersData struct {
	Servers []ServerEntry `json:"servers"`
	// Authenticated reports whether the daemon has a session. It is a
	// pointer so older daemons that do not send the field can be told
	// apart from a daemon that explicitly says "no session".
	Authenticated *bool `json:"authenticated,omitempty"`
	// Total is the number of servers returned before any client-side
	// filtering or limiting.
	Total int `json:"total"`
}

// --- Event data types ---

type StateChangedData struct {
	State        string `json:"state"`
	Server       string `json:"server,omitempty"`
	Country      string `json:"country,omitempty"`
	EntryCountry string `json:"entry_country,omitempty"`
	Error        string `json:"error,omitempty"`
}

type StatsUpdateData struct {
	RxBytes   int64 `json:"rx_bytes"`
	TxBytes   int64 `json:"tx_bytes"`
	Handshake int64 `json:"handshake_epoch"`
}

type LogData struct {
	Message string `json:"message"`
}

// --- Wire protocol helpers ---
// Each message is a single JSON line terminated by \n.

// WriteJSON writes a JSON-encoded message followed by newline.
func WriteJSON(w io.Writer, v interface{}) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	data = append(data, '\n')
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

// ReadLineLimited reads a single '\n'-terminated line up to maxBytes.
// If the line exceeds maxBytes before '\n', it fails immediately with
// ErrMessageTooLarge without buffering unbounded input.
func ReadLineLimited(r *bufio.Reader, maxBytes int) ([]byte, error) {
	if maxBytes <= 0 {
		return nil, ErrMessageTooLarge
	}

	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if err == nil {
			if len(buf)+len(frag) > maxBytes {
				return nil, ErrMessageTooLarge
			}
			if len(buf) == 0 {
				cp := make([]byte, len(frag))
				copy(cp, frag)
				return cp, nil
			}
			buf = append(buf, frag...)
			return buf, nil
		}
		if err == bufio.ErrBufferFull {
			if len(buf)+len(frag) > maxBytes {
				return nil, ErrMessageTooLarge
			}
			buf = append(buf, frag...)
			continue
		}
		if len(buf)+len(frag) > maxBytes {
			return nil, ErrMessageTooLarge
		}
		return nil, err
	}
}

// ReadJSON reads a bounded newline-delimited JSON request (MaxRequestBytes).
func ReadJSON(r *bufio.Reader, v interface{}) error {
	return ReadJSONLimited(r, v, MaxRequestBytes)
}

// ReadJSONLimited reads a newline-delimited JSON message up to maxBytes.
func ReadJSONLimited(r *bufio.Reader, v interface{}, maxBytes int) error {
	line, err := ReadLineLimited(r, maxBytes)
	if err != nil {
		return err
	}
	return json.Unmarshal(line, v)
}

// Conn wraps a net.Conn with buffered reading and synchronized JSON writes.
type Conn struct {
	Raw     net.Conn
	Reader  *bufio.Reader
	writeMu sync.Mutex
}

func NewConn(c net.Conn) *Conn {
	return &Conn{Raw: c, Reader: bufio.NewReader(c)}
}

func (c *Conn) writeWithTimeout(v interface{}, timeout time.Duration) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	if timeout > 0 {
		if err := c.Raw.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
			return err
		}
		defer func() {
			_ = c.Raw.SetWriteDeadline(time.Time{})
		}()
	}
	return WriteJSON(c.Raw, v)
}

func (c *Conn) SendRequest(req *Request) error {
	return c.writeWithTimeout(req, 5*time.Second)
}

func (c *Conn) ReadResponse() (*Response, error) {
	var resp Response
	if err := ReadJSONLimited(c.Reader, &resp, MaxResponseBytes); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Conn) SendResponse(resp *Response) error {
	return c.SendResponseTimeout(resp, 5*time.Second)
}

func (c *Conn) SendResponseTimeout(resp *Response, timeout time.Duration) error {
	return c.writeWithTimeout(resp, timeout)
}

func (c *Conn) SendEvent(evt *Event) error {
	return c.SendEventTimeout(evt, 2*time.Second)
}

func (c *Conn) SendEventTimeout(evt *Event, timeout time.Duration) error {
	return c.writeWithTimeout(evt, timeout)
}

func (c *Conn) Close() error {
	return c.Raw.Close()
}

// MarshalData is a helper to marshal a struct into json.RawMessage.
func MarshalData(v interface{}) json.RawMessage {
	data, _ := json.Marshal(v)
	return data
}
