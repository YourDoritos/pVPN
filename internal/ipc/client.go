package ipc

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
)

// ErrUnavailable marks transport failures where the daemon cannot be
// reached or the connection was lost. Callers should treat these as
// "daemon unavailable" rather than a command-level error.
var ErrUnavailable = errors.New("daemon unavailable")

// IsUnavailable reports whether err is a daemon transport failure.
func IsUnavailable(err error) bool {
	return errors.Is(err, ErrUnavailable)
}

// Client connects to the pvpnd daemon via Unix socket.
type Client struct {
	mu      sync.Mutex
	conn    *Conn
	respCh  chan *Response
	doneCh  chan struct{}
	closed  bool
	closeMu sync.Mutex

	// EventHandler is called for push events from the daemon.
	// Called from a background goroutine — must be safe for concurrent use.
	// Set it with SetEventHandler before events start arriving.
	eventMu      sync.RWMutex
	EventHandler func(*Event)
}

// SetEventHandler installs the push-event callback. The read loop is
// already running when Dial returns, so plain field assignment would race
// with event delivery.
func (c *Client) SetEventHandler(fn func(*Event)) {
	c.eventMu.Lock()
	c.EventHandler = fn
	c.eventMu.Unlock()
}

func (c *Client) eventHandler() func(*Event) {
	c.eventMu.RLock()
	fn := c.EventHandler
	c.eventMu.RUnlock()
	return fn
}

// DefaultSocketPath returns the socket path used by Dial. PVPN_SOCKET
// overrides it, matching pvpnd's own environment handling.
func DefaultSocketPath() string {
	if p := os.Getenv("PVPN_SOCKET"); p != "" {
		return p
	}
	return SocketPath
}

// Dial connects to the daemon.
func Dial() (*Client, error) {
	return DialPath(DefaultSocketPath())
}

// DialPath connects to the daemon at a custom socket path.
func DialPath(path string) (*Client, error) {
	raw, err := net.Dial("unix", path)
	if err != nil {
		return nil, fmt.Errorf("connect to daemon at %s: %w", path, err)
	}
	c := &Client{
		conn:   NewConn(raw),
		respCh: make(chan *Response, 4),
		doneCh: make(chan struct{}),
	}
	go c.readLoop()
	return c, nil
}

// readLoop continuously reads from the socket, dispatching events
// and routing responses to the response channel.
func (c *Client) readLoop() {
	defer close(c.doneCh)
	for {
		line, err := ReadLineLimited(c.conn.Reader, MaxResponseBytes)
		if err != nil {
			c.closeMu.Lock()
			closed := c.closed
			c.closeMu.Unlock()
			if !closed {
				// Send nil response to unblock any waiting Do()
				select {
				case c.respCh <- nil:
				default:
				}
			}
			return
		}

		// Try as response first
		var resp Response
		if json.Unmarshal(line, &resp) == nil && (resp.OK || resp.Error != "") {
			c.respCh <- &resp
			continue
		}

		// Try as event
		var evt Event
		if json.Unmarshal(line, &evt) == nil && evt.Type != "" {
			if fn := c.eventHandler(); fn != nil {
				fn(&evt)
			}
			continue
		}

		// Unknown message — treat as response
		if json.Unmarshal(line, &resp) == nil {
			c.respCh <- &resp
		}
	}
}

// Do sends a command and waits for the response.
func (c *Client) Do(command string, params interface{}) (*Response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var rawParams json.RawMessage
	if params != nil {
		var err error
		rawParams, err = json.Marshal(params)
		if err != nil {
			return nil, fmt.Errorf("marshal params: %w", err)
		}
	}

	req := &Request{Command: command, Params: rawParams}
	if err := c.conn.SendRequest(req); err != nil {
		return nil, fmt.Errorf("%w: send request: %v", ErrUnavailable, err)
	}

	select {
	case resp := <-c.respCh:
		if resp == nil {
			return nil, fmt.Errorf("%w: connection closed", ErrUnavailable)
		}
		return resp, nil
	case <-c.doneCh:
		return nil, fmt.Errorf("%w: connection closed", ErrUnavailable)
	}
}

// Done is closed when the connection to the daemon is lost. Long-running
// consumers (watch) use it to terminate instead of polling.
func (c *Client) Done() <-chan struct{} { return c.doneCh }

// respError converts a failed daemon response into a ProtocolError,
// defaulting an unlabelled error to runtime_error.
func respError(resp *Response) error {
	code := resp.Code
	if code == "" {
		code = CodeRuntimeError
	}
	return &ProtocolError{Code: code, Message: resp.Error}
}

func (c *Client) Status() (*StatusData, error) {
	resp, err := c.Do("status", nil)
	if err != nil {
		return nil, err
	}
	if !resp.OK {
		return nil, respError(resp)
	}
	var data StatusData
	if err := json.Unmarshal(resp.Data, &data); err != nil {
		return nil, fmt.Errorf("unmarshal status: %w", err)
	}
	return &data, nil
}

func (c *Client) Connect(server, protocol string) error {
	return c.ConnectWithProfile(server, protocol, "")
}

func (c *Client) ConnectWithProfile(server, protocol, profile string) error {
	_, err := c.ConnectWithProfileAck(server, protocol, profile)
	return err
}

// ConnectWithProfileAck sends a connect request and returns the daemon's
// acceptance acknowledgement. The tunnel is established asynchronously.
func (c *Client) ConnectWithProfileAck(server, protocol, profile string) (*ConnectAck, error) {
	resp, err := c.Do("connect", ConnectParams{Server: server, Protocol: protocol, Profile: profile})
	if err != nil {
		return nil, err
	}
	if !resp.OK {
		return nil, respError(resp)
	}
	var ack ConnectAck
	if len(resp.Data) > 0 {
		if err := json.Unmarshal(resp.Data, &ack); err != nil {
			return nil, fmt.Errorf("unmarshal connect ack: %w", err)
		}
	}
	return &ack, nil
}

func (c *Client) Disconnect() error {
	_, err := c.DisconnectAck()
	return err
}

// DisconnectAck processes a disconnect and returns the daemon's
// acknowledgement. Older daemons reply without a data payload, in which
// case the acknowledgement is empty and the caller supplies defaults.
func (c *Client) DisconnectAck() (*DisconnectAck, error) {
	resp, err := c.Do("disconnect", nil)
	if err != nil {
		return nil, err
	}
	if !resp.OK {
		return nil, respError(resp)
	}
	var ack DisconnectAck
	if len(resp.Data) > 0 {
		if err := json.Unmarshal(resp.Data, &ack); err != nil {
			return nil, fmt.Errorf("unmarshal disconnect ack: %w", err)
		}
	}
	return &ack, nil
}

func (c *Client) Login(username, password, twoFA string) error {
	resp, err := c.Do("login", LoginParams{Username: username, Password: password, TwoFA: twoFA})
	if err != nil {
		return err
	}
	if !resp.OK {
		return respError(resp)
	}
	return nil
}

func (c *Client) Servers() (*ServersData, error) {
	resp, err := c.Do("servers", nil)
	if err != nil {
		return nil, err
	}
	if !resp.OK {
		return nil, respError(resp)
	}
	var data ServersData
	if err := json.Unmarshal(resp.Data, &data); err != nil {
		return nil, fmt.Errorf("unmarshal servers: %w", err)
	}
	return &data, nil
}

// DaemonInfo asks the daemon for its process and configuration details.
func (c *Client) DaemonInfo() (*DaemonInfo, error) {
	resp, err := c.Do("daemon-info", nil)
	if err != nil {
		return nil, err
	}
	if !resp.OK {
		return nil, respError(resp)
	}
	var data DaemonInfo
	if err := json.Unmarshal(resp.Data, &data); err != nil {
		return nil, fmt.Errorf("unmarshal daemon info: %w", err)
	}
	return &data, nil
}

// NotifySettingsChanged tells the daemon to reload config and apply any
// settings that can take effect on a live connection (e.g., kill switch).
func (c *Client) NotifySettingsChanged() {
	c.Do("settings", nil)
}

func (c *Client) Logout() error {
	resp, err := c.Do("logout", nil)
	if err != nil {
		return err
	}
	if !resp.OK {
		return respError(resp)
	}
	return nil
}

func (c *Client) Close() error {
	c.closeMu.Lock()
	c.closed = true
	c.closeMu.Unlock()
	return c.conn.Close()
}
