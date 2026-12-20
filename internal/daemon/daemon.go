package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/YourDoritos/pvpn/internal/api"
	"github.com/YourDoritos/pvpn/internal/config"
	"github.com/YourDoritos/pvpn/internal/ipc"
	"github.com/YourDoritos/pvpn/internal/network"
	"github.com/YourDoritos/pvpn/internal/vpn"
)

const (
	defaultMaxClients   = 64
	ipcFrameReadTimeout = 5 * time.Second
	ipcWriteTimeout     = 2 * time.Second
	clientEventBuffer   = 64

	// statsBroadcastInterval is how often broadcastStats pushes a
	// stats-update event to watch clients (shell bar, TUI). Clients
	// derive rx/tx rates from the byte-counter delta over the
	// inter-arrival interval, so this directly sets how fresh the
	// displayed rates are. 500ms keeps them near-live without the
	// jitter (and 10 WG stats queries/sec) of a 100ms tick.
	statsBroadcastInterval = 500 * time.Millisecond
)

type clientState struct {
	conn   *ipc.Conn
	events chan *ipc.Event
	done   chan struct{}
	once   sync.Once
}

func (cs *clientState) close() {
	cs.once.Do(func() {
		close(cs.done)
		_ = cs.conn.Close()
	})
}

// Daemon is the privileged VPN service.
type Daemon struct {
	mu sync.RWMutex

	// connectMu serializes doConnect so two overlapping connect requests
	// cannot race each other into an inconsistent state (F-11 regression
	// guard). Without this, a second connect arriving while the first is
	// still setting up the tunnel can stomp the first attempt's partial
	// state and leave the daemon believing it's connected while the kill
	// switch table is missing (verified reproducible pre-v0.2.1). d.mu
	// (the data RWMutex) is deliberately NOT held for the full connect
	// because cmdStatus acquires d.mu.RLock and must stay responsive.
	connectMu sync.Mutex

	// connectGen and connectCancel (guarded by mu) track connection/disconnection
	// intent so a cancelled or superseded connect attempt cannot publish itself
	// as active after cmdDisconnect/cmdLogout or a newer cmdConnect.
	connectGen    uint64
	connectCancel context.CancelFunc
	statsCancel   context.CancelFunc

	// initSessionMu gates retries of initSession from the wake / network
	// change handlers. If the boot-time initSession failed (e.g. WiFi
	// not yet up, DNS not ready) the daemon would otherwise stay without
	// a server list until restart. TryLock ensures back-to-back wake +
	// netmon events don't pile up multiple in-flight retries.
	initSessionMu sync.Mutex

	cfgMu  sync.RWMutex
	cfg    *config.Config
	client *api.Client
	store  *api.SessionStore
	conn   *vpn.Connection

	vpnInfo    *api.VPNInfoResponse
	serverList []api.LogicalServer

	// Connected IPC clients for push events
	clients      map[*ipc.Conn]*clientState
	clientsMu    sync.RWMutex
	maxClients   int
	frameTimeout time.Duration

	sessionReady chan struct{} // closed when initSession completes

	// initBackoff / initNextAttempt pace retryInitSessionIfStuck. Without
	// them, every netlink event (WiFi roam, DHCP renew, IPv6 RA, carrier
	// flap, veth churn) re-ran a full session init for as long as the
	// server list stayed empty — and a rate-limited GetServers guarantees
	// it stays empty, so the failure fed itself. Measured at ~0.7 req/s
	// sustained, which keeps a Proton rate-limit window open forever.
	// Guarded by mu.
	initBackoff     time.Duration
	initNextAttempt time.Time

	// initFailed records that the last initSession attempt failed with
	// a server-list-relevant error (typically GetVPNInfo). It widens
	// the retry condition beyond "server list empty": with a cached
	// list seeded at boot, a failed *validation* used to be invisible
	// to retryInitSessionIfStuck forever. Guarded by mu.
	initFailed bool

	// Auto-connect supervisor state (guarded by mu). The supervisor
	// retries a failed auto-connect indefinitely with exponential
	// backoff (30s doubling to 5m, honoring Retry-After) until it
	// succeeds, the user disconnects/logs out, or the failure is a
	// permanent auth death. This replaces the one-shot boot attempt
	// that gave up permanently when WiFi/DHCP/clock weren't ready —
	// the exact sequence that left the preboot kill switch loaded
	// with no tunnel and no recourse.
	//
	// userStopped is the user's explicit "stay disconnected" intent
	// (cmdDisconnect/cmdLogout/permanent failure). It stops the
	// supervisor and tells the reconciler the kill switch is NOT
	// desired. Cleared by a fresh connect/login/supervisor start.
	autoRetryActive      bool
	autoRetryInFlight    bool
	autoRetryNextAt      time.Time
	autoRetrySince       time.Time
	autoRetryLastAttempt time.Time
	autoBackoff          time.Duration
	userStopped          bool

	// Hooks (indirected for tests; production defaults set in New).
	hasDefaultRouteFn   func() bool
	killSwitchPresentFn func() bool
	restorePrebootFn    func() (bool, error)

	// serverCache persists the logical server list across restarts. Set
	// in Run; nil in tests, which keeps them independent of on-disk
	// state.
	serverCache *api.ServerCache

	listener net.Listener
	sleepMon *sleepMonitor
	netMon   *networkMonitor
	ctx      context.Context
	cancel   context.CancelFunc

	// version is injected by the pvpnd binary; reported by daemon-info.
	version string
	// startedAt backs daemon-info uptime.
	startedAt time.Time
	// socketPath is the live listener path (honors PVPN_SOCKET).
	socketPath string

	// Connection intent surfaced by cmdStatus so polling clients see
	// Connecting while the async connect is still in flight, and Error
	// with the last real failure instead of a bare Disconnected.
	// Guarded by mu.
	connectInFlight   bool
	connectingServer  string
	connectingCountry string
	connectingEntry   string
	lastError         string
	// lastProfile is the named profile the published connection was
	// built with ("" = none). Set at publish time in doConnect.
	lastProfile string

	// emergencyCleanup tears down orphaned kill switch state when a
	// disconnect arrives with no live connection (see cmdDisconnect).
	// Indirected so tests never touch the host network.
	emergencyCleanup func() error
}

// New creates a new daemon instance.
func New(cfg *config.Config, client *api.Client, store *api.SessionStore) *Daemon {
	ctx, cancel := context.WithCancel(context.Background())
	return &Daemon{
		cfg:               cfg,
		client:            client,
		store:             store,
		clients:           make(map[*ipc.Conn]*clientState),
		maxClients:        defaultMaxClients,
		frameTimeout:      ipcFrameReadTimeout,
		sessionReady:      make(chan struct{}),
		ctx:               ctx,
		cancel:            cancel,
		startedAt:         time.Now(),
		version:           "dev",
		emergencyCleanup:  vpn.EmergencyCleanup,
		hasDefaultRouteFn: vpn.HasDefaultRoute,
		// KillSwitchPresent shells out to nft; indirection keeps the
		// reconciler unit-testable without touching the host.
		killSwitchPresentFn: vpn.KillSwitchPresent,
		restorePrebootFn:    vpn.RestorePrebootKillSwitch,
	}
}

// SetVersion records the daemon binary version for daemon-info. It must
// be called before Run; later calls are harmless but not expected.
func (d *Daemon) SetVersion(v string) {
	if v == "" {
		return
	}
	d.mu.Lock()
	d.version = v
	d.mu.Unlock()
}

// Run starts the daemon: IPC listener + optional auto-connect.
func (d *Daemon) Run(socketPath string) error {
	d.mu.Lock()
	d.socketPath = socketPath
	d.mu.Unlock()

	// Ensure socket directory exists
	if err := os.MkdirAll(filepath.Dir(socketPath), 0755); err != nil {
		return fmt.Errorf("create socket dir: %w", err)
	}
	// Remove stale socket
	os.Remove(socketPath)

	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return fmt.Errorf("listen %s: %w", socketPath, err)
	}
	d.listener = ln

	// Restrict socket to root + members of the pvpn group. If the group
	// doesn't exist (fresh install without the group, dev/test loops),
	// fall back to root-only (0600) — daemon still works, but only root
	// can talk to it until the group is created.
	if grp, err := user.LookupGroup(config.SocketGroup); err == nil {
		gid, convErr := strconv.Atoi(grp.Gid)
		if convErr != nil {
			log.Printf("warning: parse pvpn gid %q: %v — falling back to root-only socket", grp.Gid, convErr)
			os.Chmod(socketPath, 0600)
		} else if err := os.Chown(socketPath, 0, gid); err != nil {
			log.Printf("warning: chown socket to root:%s: %v — falling back to root-only", config.SocketGroup, err)
			os.Chmod(socketPath, 0600)
		} else {
			os.Chmod(socketPath, 0660)
		}
	} else {
		log.Printf("warning: group %q not found — IPC socket restricted to root. Create the group and add your user to enable unprivileged clients.", config.SocketGroup)
		os.Chmod(socketPath, 0600)
	}

	log.Printf("Daemon listening on %s", socketPath)

	// Pin the API client's resolver to the IPs written on the last
	// successful connect. At boot, the preboot kill switch blocks DNS
	// egress, so the first API call would fail without this — see
	// internal/vpn/preboot.go and api.Client.SetPinnedAPIIPs.
	if pinned := vpn.LoadPinnedAPIIPs(); len(pinned) > 0 {
		d.client.SetPinnedAPIIPs(pinned)
		log.Printf("Pinned %d Proton API IP(s) from %s", len(pinned), "/var/lib/pvpn/api-ips.txt")
	}

	// Clean up any stale VPN state from a previous daemon instance
	vpn.ForceCleanup()
	// Reconcile orphaned preboot/runtime kill switch if disabled in config.toml.
	d.cfgMu.RLock()
	killSwitchEnabled := d.cfg.Connection.KillSwitch
	d.cfgMu.RUnlock()
	vpn.ReconcileKillSwitch(killSwitchEnabled)

	// Monitor system suspend/resume to trigger VPN reconnection on wake
	d.sleepMon = newSleepMonitor(d.onSystemWake)

	// Monitor network link and address changes so a pulled cable /
	// WiFi switch / DHCP renew triggers a reconnect check within
	// ~500ms instead of waiting for the next WireGuard handshake
	// poll (F-12 fix).
	d.netMon = newNetworkMonitor(d.onNetworkChange)

	// Seed the server list from disk before anything else. /vpn/v1/logicals
	// is the heaviest and most rate-limited call the client makes, and a
	// daemon that starts with an empty list is the exact condition that
	// used to drive retryInitSessionIfStuck on every netlink event. With
	// a cache we start usable — and stay usable if the API is unreachable.
	d.serverCache = api.NewServerCache(config.ServerCacheFile())
	if servers, age, err := d.serverCache.Load(); err != nil {
		log.Printf("Server cache unusable (will refetch): %v", err)
	} else if len(servers) > 0 {
		d.mu.Lock()
		d.serverList = servers
		d.mu.Unlock()
		log.Printf("Loaded %d servers from cache (age %s)", len(servers), age.Round(time.Minute))
	}

	// Try to restore session and load servers in background. This holds
	// initSessionMu so a netlink event arriving mid-fetch cannot start a
	// second, concurrent full init (which used to fetch the whole 18k
	// server list twice within the same second).
	go func() {
		d.initSessionMu.Lock()
		defer d.initSessionMu.Unlock()
		d.noteInitResult(d.initSession())
	}()

	// Auto-connect if configured: arm the supervisor (it performs the
	// first attempt itself once session init has signalled, a default
	// route exists, and any retry pacing has elapsed).
	go d.autoConnect()

	// Timer-driven retry + reconciliation loop. Retries used to depend
	// entirely on netlink/wake events firing *after* a backoff gate
	// opened; events arriving inside the gate were dropped and never
	// re-fired. This loop checks due work every second regardless.
	go d.retryLoop()

	// Accept IPC clients
	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-d.ctx.Done():
				return nil
			default:
				log.Printf("Accept error: %v", err)
				continue
			}
		}
		cs, ok := d.registerClient(ipc.NewConn(conn))
		if !ok {
			_ = conn.Close()
			continue
		}
		go d.handleClient(cs)
	}
}

// Stop shuts down the daemon.
func (d *Daemon) Stop() {
	d.cancel()
	d.sleepMon.Stop()
	d.netMon.Stop()
	if d.listener != nil {
		d.listener.Close()
	}

	// Close all IPC clients so handler/writer goroutines exit.
	d.clientsMu.Lock()
	for _, cs := range d.clients {
		cs.close()
	}
	d.clientsMu.Unlock()

	// Cancel any in-flight connect and wait for it to clean up before ForceCleanup.
	d.mu.Lock()
	d.connectGen++
	if d.connectCancel != nil {
		d.connectCancel()
		d.connectCancel = nil
	}
	d.mu.Unlock()

	d.connectMu.Lock()
	d.mu.Lock()
	d.stopStatsBroadcasterLocked()
	conn := d.conn
	d.conn = nil
	d.mu.Unlock()
	if conn != nil {
		conn.Disconnect()
	}
	d.connectMu.Unlock()

	if conn == nil {
		// Explicit stop with no live tunnel: lift orphaned kill switch
		// state instead of preserving it. ForceCleanup deliberately
		// preserves the preboot table (correct at *startup*, where the
		// oneshot just loaded it) — but a user stopping the daemon
		// while wedged (failed auto-connect, table loaded, no
		// Connection to tear down) must not be left blackholed by
		// `systemctl stop pvpnd`. A crash never reaches here, so the
		// fail-closed guarantee for crashes is unchanged.
		cleanup := d.emergencyCleanup
		if cleanup != nil {
			if err := cleanup(); err != nil {
				log.Printf("Stop: emergency cleanup of orphaned state failed: %v", err)
			}
			return
		}
	}
	vpn.ForceCleanup()
}

func (d *Daemon) signalSessionReady() {
	select {
	case <-d.sessionReady:
		// already closed
	default:
		close(d.sessionReady)
	}
}

// initSession validates the saved session and loads the server list.
// Returns the error that left the daemon without a server list, or nil
// on full success. Callers must pass the result to noteInitResult so the
// retry pacing stays correct.
func (d *Daemon) initSession() error {
	defer d.signalSessionReady()

	if !d.client.IsAuthenticated() {
		return nil
	}
	ctx, cancel := context.WithTimeout(d.ctx, 30*time.Second)
	defer cancel()

	info, err := d.client.GetVPNInfo(ctx)
	if err != nil {
		// Only clear the session for permanent auth errors (revoked token,
		// disabled account, etc.). Transient errors (network timeout, DNS
		// not ready at boot, API hiccup) should NOT destroy the session —
		// the tokens may still be perfectly valid.
		if api.IsAuthError(err) {
			log.Printf("Session invalid (auth error): %v", err)
			d.client.SetSession("", "", "")
		} else {
			log.Printf("Session validation failed (transient, keeping session): %v", err)
		}
		return err
	}
	d.mu.Lock()
	d.vpnInfo = info
	d.mu.Unlock()
	log.Printf("Session restored: %s (tier %d)", info.VPN.PlanTitle, info.VPN.MaxTier)

	// Load server list. A cache entry that is still fresh spares us the
	// multi-megabyte fetch entirely.
	if d.serverCache != nil {
		if cached, age, cacheErr := d.serverCache.Load(); cacheErr == nil && api.Fresh(age) {
			d.mu.Lock()
			d.serverList = cached
			d.mu.Unlock()
			log.Printf("Server list still fresh (age %s), skipping fetch", age.Round(time.Minute))
			return nil
		}
	}

	servers, err := d.client.GetServers(ctx)
	if err != nil {
		// A stale cache beats no list at all: it keeps the daemon
		// connectable and, critically, stops retryInitSessionIfStuck
		// from firing on every netlink event for the rest of the session.
		d.mu.RLock()
		haveList := len(d.serverList) > 0
		d.mu.RUnlock()
		if haveList {
			log.Printf("Server refresh failed, keeping cached list: %v", err)
			return nil
		}
		log.Printf("Failed to load servers: %v", err)
		return err
	}
	d.mu.Lock()
	d.serverList = servers.LogicalServers
	d.mu.Unlock()
	log.Printf("Loaded %d servers", len(servers.LogicalServers))

	if d.serverCache != nil {
		if err := d.serverCache.Save(servers.LogicalServers); err != nil {
			log.Printf("Warning: could not cache server list: %v", err)
		}
	}
	return nil
}

// Retry pacing for a session init that left us without a server list.
const (
	initRetryMin = 30 * time.Second
	initRetryMax = 30 * time.Minute
)

// noteInitResult records the outcome of an initSession attempt and sets
// the earliest time the next one may run. On success the pacing resets.
// On a rate-limit error we wait out whatever the API asked for rather
// than applying our own (usually shorter) backoff.
func (d *Daemon) noteInitResult(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if err == nil {
		d.initBackoff = 0
		d.initNextAttempt = time.Time{}
		d.initFailed = false
		return
	}
	d.initFailed = true

	wait := d.initBackoff * 2
	if wait < initRetryMin {
		wait = initRetryMin
	}
	if wait > initRetryMax {
		wait = initRetryMax
	}

	// Honor the server's own cooldown when it is longer than ours.
	if api.IsRateLimit(err) {
		if ra := api.RetryAfter(err); ra > wait {
			wait = ra
		}
		log.Printf("Session init rate-limited; next attempt in %s", wait.Round(time.Second))
	}

	d.initBackoff = wait
	d.initNextAttempt = time.Now().Add(wait)
}

// Auto-connect supervisor tuning. Retries are deliberately patient:
// every attempt costs a Proton certificate request (the most
// aggressively rate-limited call the client makes), so the floor is
// 30s between attempts, doubling to a 5-minute cap — the same shape
// doReconnect already uses for an established tunnel.
const (
	autoRetryMin      = 30 * time.Second
	autoRetryMax      = 5 * time.Minute
	autoRouteGateWait = 2 * time.Minute // after this, attempt even with no default route seen
	reconcileEvery    = 30 * time.Second
)

var errNoSuitableServer = errors.New("no suitable server found")

func (d *Daemon) autoConnect() {
	if !d.autoConnectEnabled() {
		return
	}
	d.activateAutoRetry()
}

// activateAutoRetry (re)arms the supervisor. Idempotent: arming an
// already-armed supervisor does not disturb its schedule.
func (d *Daemon) activateAutoRetry() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.userStopped = false
	if d.autoRetryActive {
		return
	}
	d.autoRetryActive = true
	d.autoRetrySince = time.Now()
	d.autoRetryNextAt = time.Now()
}

// stopAutoRetry disarms the supervisor and records explicit user
// intent to stay disconnected (disconnect/logout/permanent failure).
func (d *Daemon) stopAutoRetryLocked() {
	d.autoRetryActive = false
	d.autoRetryNextAt = time.Time{}
	d.autoRetrySince = time.Time{}
	d.autoBackoff = 0
	d.userStopped = true
}

// isPermanentConnectError reports failures retrying cannot fix:
// a dead session (revoked refresh token, disabled account, ...) or
// no suitable server. Everything else at boot — network unreachable,
// DNS failure, TLS/clock verification, timeouts, 5xx, rate limits —
// is transient: the environment that caused it (WiFi association,
// DHCP, time sync) routinely fixes itself minutes later.
func isPermanentConnectError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errNoSuitableServer) {
		return true
	}
	var reqErr *api.RequestError
	if errors.As(err, &reqErr) {
		return reqErr.IsAuthError()
	}
	return false
}

// retryLoop is the timer-driven heartbeat: every second it checks
// whether init-retry or auto-retry work is due (previously this
// depended entirely on netlink/wake events arriving after a backoff
// gate opened — events inside the gate were dropped forever), and
// every reconcileEvery it repairs drift between the kill switch the
// config wants and the one the kernel actually has.
func (d *Daemon) retryLoop() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var sinceReconcile time.Duration
	for {
		select {
		case <-d.ctx.Done():
			return
		case <-ticker.C:
			d.retryInitSessionIfStuck()
			d.supervisorTick()
			sinceReconcile += time.Second
			if sinceReconcile >= reconcileEvery {
				sinceReconcile = 0
				d.reconcileKillSwitchTick()
			}
		}
	}
}

// supervisorTick starts one auto-connect attempt when the schedule is
// due. The attempt itself runs in its own goroutine so the tick loop
// stays responsive; autoRetryInFlight single-flights attempts.
func (d *Daemon) supervisorTick() {
	// Session init must have signalled at least once (success or
	// failure — sessionReady closes either way, deliberately).
	select {
	case <-d.sessionReady:
	default:
		return
	}

	now := time.Now()
	d.mu.Lock()
	if !d.autoRetryActive || d.userStopped || d.autoRetryInFlight || d.connectInFlight || d.conn != nil {
		d.mu.Unlock()
		return
	}
	if !d.autoRetryNextAt.IsZero() && now.Before(d.autoRetryNextAt) {
		d.mu.Unlock()
		return
	}
	since := d.autoRetrySince
	d.mu.Unlock()

	// Gate on reality, not systemd ordering: network-online.target
	// only means the network stack started, not that WiFi has
	// associated and DHCP has produced a default route. Burning the
	// first attempt (and a rate-limited cert request) before a route
	// exists is what wedged boots permanently. Wait — without
	// consuming backoff — until a route appears; after
	// autoRouteGateWait, attempt anyway in case the route check is
	// unsuitable for the setup (exotic routing, proxy-only).
	if fn := d.hasDefaultRouteFn; fn != nil && !fn() && time.Since(since) < autoRouteGateWait {
		return
	}

	d.mu.Lock()
	if !d.autoRetryActive || d.userStopped || d.autoRetryInFlight {
		d.mu.Unlock()
		return
	}
	d.autoRetryInFlight = true
	d.autoRetryLastAttempt = now
	d.mu.Unlock()

	go func() {
		attempted, err := d.attemptAutoConnect()
		d.mu.Lock()
		defer d.mu.Unlock()
		d.autoRetryInFlight = false
		if !d.autoRetryActive || d.userStopped {
			return // disconnected/logged out mid-attempt
		}
		if !attempted {
			// Nothing to attempt yet (not authenticated / no servers
			// loaded / a connection appeared). Re-check shortly;
			// login/init-retry will arm the real work.
			d.autoRetryNextAt = time.Now().Add(5 * time.Second)
			return
		}
		if err == nil {
			d.autoRetryActive = false
			d.autoRetryNextAt = time.Time{}
			d.autoRetrySince = time.Time{}
			d.autoBackoff = 0
			return
		}
		if isPermanentConnectError(err) {
			log.Printf("Auto-connect: permanent failure, giving up retrying until next login/connect: %v", err)
			d.stopAutoRetryLocked()
			return
		}
		wait := d.nextAutoBackoffLocked(err)
		d.autoRetryNextAt = time.Now().Add(wait)
		log.Printf("Auto-connect failed (%v); retrying in %s", err, wait.Round(time.Second))
	}()
}

// nextAutoBackoffLocked computes the pause before the next attempt:
// exponential from autoRetryMin to autoRetryMax, stretched to the
// server's Retry-After (minimum 2m) when rate-limited. Caller holds mu.
func (d *Daemon) nextAutoBackoffLocked(err error) time.Duration {
	wait := d.autoBackoff * 2
	if wait < autoRetryMin {
		wait = autoRetryMin
	}
	if api.IsRateLimit(err) {
		if ra := api.RetryAfter(err); ra > wait {
			wait = ra
		}
		if wait < 2*time.Minute {
			wait = 2 * time.Minute
		}
	}
	if wait > autoRetryMax && !api.IsRateLimit(err) {
		wait = autoRetryMax
	}
	// Store the capped value as the base for the next doubling so a
	// long Retry-After doesn't poison later non-rate-limit backoffs.
	d.autoBackoff = wait
	if d.autoBackoff > autoRetryMax {
		d.autoBackoff = autoRetryMax
	}
	return wait
}

// nudgeAutoRetry pulls a pending attempt sooner after a network/wake
// event, respecting the autoRetryMin floor since the last attempt
// and Proton's rate-limit cooldown. This is what makes WiFi joining
// (or finishing joining) recover within seconds instead of waiting
// out a backoff that was computed while the interface was down.
func (d *Daemon) nudgeAutoRetry() {
	if d.client != nil && d.client.RateLimitedFor() > 0 {
		return
	}
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.autoRetryActive || d.userStopped || d.autoRetryInFlight {
		return
	}
	if !d.autoRetryLastAttempt.IsZero() && now.Sub(d.autoRetryLastAttempt) < autoRetryMin {
		return
	}
	soon := now.Add(2 * time.Second)
	if d.autoRetryNextAt.After(soon) {
		d.autoRetryNextAt = soon
	}
}

// reconcileKillSwitchTick repairs drift between the kill switch the
// configuration wants and the table the kernel actually has:
//
//   - tunnel up, wanted, table missing (firewall flushed nftables):
//     reinstall it for the live tunnel;
//   - no tunnel, wanted, table missing: reload the persisted preboot
//     ruleset (last known-good policy);
//   - not wanted (kill switch off, or user explicitly disconnected /
//     logged out) but a table is present: remove the orphan — this is
//     the wedged-boot blackhole, repaired without human intervention
//     if every other path missed it.
//
// Desired = config kill switch on AND no explicit user stop. At boot
// userStopped is false, so a preboot table with auto-connect disabled
// is preserved (fail-closed); an explicit disconnect flips
// userStopped and the next tick lifts any leftover.
func (d *Daemon) reconcileKillSwitchTick() {
	d.cfgMu.RLock()
	ksEnabled := d.cfg.Connection.KillSwitch
	d.cfgMu.RUnlock()

	d.mu.RLock()
	conn := d.conn
	desired := ksEnabled && !d.userStopped
	d.mu.RUnlock()

	presentFn := d.killSwitchPresentFn
	if presentFn == nil {
		presentFn = vpn.KillSwitchPresent
	}
	present := presentFn()

	if conn != nil {
		st := conn.State()
		switch {
		case desired && !present && (st == vpn.StateConnected || st == vpn.StateReconnecting || st == vpn.StateConnecting):
			log.Printf("Reconciler: kill switch table missing under live tunnel — reinstalling")
			if err := conn.EnsureKillSwitch(); err != nil {
				log.Printf("Reconciler: reinstall kill switch: %v", err)
			}
		case !desired && present:
			log.Printf("Reconciler: kill switch no longer desired — disabling on live connection")
			if err := conn.SetKillSwitch(false); err != nil {
				log.Printf("Reconciler: disable kill switch: %v", err)
			}
		}
		return
	}

	switch {
	case desired && !present:
		restoreFn := d.restorePrebootFn
		if restoreFn == nil {
			restoreFn = vpn.RestorePrebootKillSwitch
		}
		attempted, err := restoreFn()
		if attempted {
			if err != nil {
				log.Printf("Reconciler: restore preboot kill switch: %v", err)
			} else {
				log.Printf("Reconciler: restored preboot kill switch table")
			}
		}
	case !desired && present:
		log.Printf("Reconciler: orphaned kill switch table present with no tunnel — removing")
		cleanup := d.emergencyCleanup
		if cleanup == nil {
			cleanup = vpn.EmergencyCleanup
		}
		if err := cleanup(); err != nil {
			log.Printf("Reconciler: orphan cleanup: %v", err)
		}
	}
}

func (d *Daemon) autoConnectEnabled() bool {
	d.cfgMu.RLock()
	defer d.cfgMu.RUnlock()
	return d.cfg.Connection.AutoConnect
}

// attemptAutoConnect performs one auto-connect attempt and reports
// whether an attempt actually consumed a connect (attempted) and its
// error, so the supervisor can schedule retries. Split from the old
// one-shot doAutoConnect: a successful late initSession recovery
// re-arms the supervisor (see retryInitSessionIfStuck) instead of
// calling this directly.
func (d *Daemon) attemptAutoConnect() (bool, error) {
	d.mu.RLock()
	authenticated := d.client.IsAuthenticated()
	servers := d.serverList
	conn := d.conn
	d.mu.RUnlock()

	if !authenticated || len(servers) == 0 || conn != nil {
		return false, nil
	}

	// Smart auto-connect: use last country + saved filters to find best server
	d.cfgMu.RLock()
	country := d.cfg.Server.LastCountry
	filterTor := d.cfg.Server.FilterTor
	filterStreaming := d.cfg.Server.FilterStreaming
	filterSecureCore := d.cfg.Server.FilterSecureCore
	filterP2P := d.cfg.Server.FilterP2P
	defaultProfile := d.cfg.DefaultProfile
	d.cfgMu.RUnlock()

	filter := api.ServerFilter{
		OnlineOnly: true,
		Country:    country,
		Tor:        filterTor,
		Streaming:  filterStreaming,
		SecureCore: filterSecureCore,
		P2P:        filterP2P,
	}
	server := api.FindFastestServer(servers, filter, d.userTier())

	// Fallback: try without filters, then without country
	if server == nil {
		filter.Tor = false
		filter.Streaming = false
		filter.SecureCore = false
		filter.P2P = false
		server = api.FindFastestServer(servers, filter, d.userTier())
	}
	if server == nil {
		filter.Country = ""
		server = api.FindFastestServer(servers, filter, d.userTier())
	}
	if server == nil {
		log.Printf("Auto-connect: no suitable server found")
		return true, errNoSuitableServer
	}

	log.Printf("Auto-connecting to %s (%s)...", server.Name, server.ExitCountry)
	gen := d.nextConnectGen()

	// Publish the in-flight intent so polling clients see Connecting
	// during the boot-time auto-connect too. Skip if a newer request
	// already superseded this generation.
	d.mu.Lock()
	if d.connectGen == gen {
		d.connectInFlight = true
		d.connectingServer = server.Name
		d.connectingCountry = server.ExitCountry
		d.connectingEntry = server.EntryCountry
		d.lastError = ""
	}
	d.mu.Unlock()

	// Pass no explicit protocol: the active profile is applied inside
	// doConnect, and its protocol must be honored. Pre-reading
	// d.cfg.Connection.Protocol here would capture the value before
	// applyProfile runs.
	err := d.doConnect(server, "", gen, defaultProfile)

	d.mu.Lock()
	if d.connectGen == gen {
		d.connectInFlight = false
		d.connectingServer = ""
		d.connectingCountry = ""
		d.connectingEntry = ""
		if err != nil && !errors.Is(err, context.Canceled) {
			d.lastError = err.Error()
		}
	}
	d.mu.Unlock()

	if err != nil && !errors.Is(err, context.Canceled) {
		log.Printf("Auto-connect failed: %v", err)
	}
	return true, err
}

func (d *Daemon) registerClient(c *ipc.Conn) (*clientState, bool) {
	d.clientsMu.Lock()
	defer d.clientsMu.Unlock()

	if d.maxClients > 0 && len(d.clients) >= d.maxClients {
		return nil, false
	}
	cs := &clientState{
		conn:   c,
		events: make(chan *ipc.Event, clientEventBuffer),
		done:   make(chan struct{}),
	}
	d.clients[c] = cs
	go d.clientWriter(cs)
	return cs, true
}

func (d *Daemon) unregisterClient(c *ipc.Conn) {
	d.clientsMu.Lock()
	cs := d.clients[c]
	delete(d.clients, c)
	d.clientsMu.Unlock()
	if cs != nil {
		cs.close()
	}
}

func (d *Daemon) clientWriter(cs *clientState) {
	for {
		select {
		case <-cs.done:
			return
		case <-d.ctx.Done():
			cs.close()
			return
		case evt := <-cs.events:
			if err := cs.conn.SendEventTimeout(evt, ipcWriteTimeout); err != nil {
				cs.close()
				return
			}
		}
	}
}

func (d *Daemon) handleClient(cs *clientState) {
	defer d.unregisterClient(cs.conn)

	timeout := d.frameTimeout
	if timeout <= 0 {
		timeout = ipcFrameReadTimeout
	}

	for {
		// Idle between requests: wait without timeout so quiet TUI sessions
		// stay connected, then enforce a bounded read deadline as soon as
		// a request frame begins arriving.
		_ = cs.conn.Raw.SetReadDeadline(time.Time{})
		if _, err := cs.conn.Reader.Peek(1); err != nil {
			return
		}
		_ = cs.conn.Raw.SetReadDeadline(time.Now().Add(timeout))

		var req ipc.Request
		if err := ipc.ReadJSON(cs.conn.Reader, &req); err != nil {
			if errors.Is(err, ipc.ErrMessageTooLarge) {
				_ = cs.conn.SendResponseTimeout(&ipc.Response{
					OK:    false,
					Error: err.Error(),
				}, ipcWriteTimeout)
			}
			return
		}
		_ = cs.conn.Raw.SetReadDeadline(time.Time{})

		resp := d.handleCommand(&req, cs.conn)
		if err := cs.conn.SendResponseTimeout(resp, ipcWriteTimeout); err != nil {
			return
		}
	}
}

func (d *Daemon) handleCommand(req *ipc.Request, c *ipc.Conn) *ipc.Response {
	switch req.Command {
	case "status":
		return d.cmdStatus()
	case "connect":
		return d.cmdConnect(req.Params)
	case "disconnect":
		return d.cmdDisconnect()
	case "login":
		return d.cmdLogin(req.Params)
	case "servers":
		return d.cmdServers()
	case "settings":
		return d.cmdSettings(req.Params)
	case "logout":
		return d.cmdLogout()
	case "daemon-info":
		return d.cmdDaemonInfo()
	default:
		return &ipc.Response{
			OK:    false,
			Code:  ipc.CodeUnknownCommand,
			Error: fmt.Sprintf("unknown command: %s", req.Command),
		}
	}
}

// cmdDaemonInfo reports process-level state for `pvpnctl daemon --json`.
func (d *Daemon) cmdDaemonInfo() *ipc.Response {
	d.mu.RLock()
	socketPath := d.socketPath
	version := d.version
	startedAt := d.startedAt
	authenticated := d.client.IsAuthenticated()
	d.mu.RUnlock()

	d.cfgMu.RLock()
	killSwitch := d.cfg.Connection.KillSwitch
	d.cfgMu.RUnlock()

	info := ipc.DaemonInfo{
		SocketPath:    socketPath,
		Reachable:     true,
		Authenticated: authenticated,
		KillSwitch:    killSwitch,
		Version:       version,
	}
	if !startedAt.IsZero() {
		info.UptimeSec = int64(time.Since(startedAt).Seconds())
	}

	return &ipc.Response{OK: true, Data: ipc.MarshalData(info)}
}

func (d *Daemon) cmdStatus() *ipc.Response {
	d.mu.RLock()
	conn := d.conn
	inFlight := d.connectInFlight
	connectingServer := d.connectingServer
	connectingCountry := d.connectingCountry
	connectingEntry := d.connectingEntry
	lastError := d.lastError
	authenticated := d.client.IsAuthenticated()
	vpnInfo := d.vpnInfo
	retryActive := d.autoRetryActive
	retryNextAt := d.autoRetryNextAt
	userStopped := d.userStopped
	lastProfile := d.lastProfile
	d.mu.RUnlock()

	d.cfgMu.RLock()
	ksEnabled := d.cfg.Connection.KillSwitch
	d.cfgMu.RUnlock()

	data := ipc.StatusData{State: "Disconnected"}

	if !authenticated {
		data.State = "not_authenticated"
		return &ipc.Response{OK: true, Data: ipc.MarshalData(data)}
	}

	data.Username = d.client.LoginEmail()
	if vpnInfo != nil {
		data.PlanName = vpnInfo.VPN.PlanTitle
	}

	switch {
	case inFlight:
		// A connect request has been accepted but the tunnel is not up
		// yet. Reporting Disconnected here made polling clients race the
		// asynchronous connect and show the wrong state.
		data.State = "Connecting"
		data.Server = connectingServer
		data.Country = connectingCountry
		data.EntryCountry = connectingEntry
	case conn != nil:
		info := conn.Info()
		data.State = info.State.String()
		data.Server = info.ServerName
		data.ServerIP = info.ServerIP
		data.Country = info.ServerCountry
		data.City = info.ServerCity
		data.EntryCountry = info.EntryCountry
		if !info.ConnectedAt.IsZero() {
			data.ConnectedAt = info.ConnectedAt.UTC().Format(time.RFC3339)
		}
		if info.State == vpn.StateConnected && !info.ConnectedAt.IsZero() {
			data.Duration = int64(time.Since(info.ConnectedAt).Seconds())
			if stats, err := conn.Stats(); err == nil {
				data.RxBytes = stats.RxBytes
				data.TxBytes = stats.TxBytes
				data.Handshake = stats.LastHandshake.Unix()
			}
			// info was taken from conn.Info() above and already carries
			// both fields live; re-fetching would take the lock twice
			// more and could tear across a mapping lapsing.
			data.ForwardedPort = info.ForwardedPort
			data.ForwardedProto = info.ForwardedProto
		}
		if info.LastError != nil {
			data.LastError = info.LastError.Error()
		}
		data.Protocol = conn.Protocol()
		data.Profile = lastProfile
	case lastError != "":
		// The last connect attempt failed before a Connection object was
		// published. Surface the real reason instead of Disconnected.
		data.State = "Error"
		data.LastError = lastError
	}

	// Supervisor visibility: between attempts the state above reads
	// Error (or Disconnected before the first failure). Say plainly
	// that a retry is owed and when, and that the kill switch is
	// holding traffic meanwhile — the wedged-boot blackhole used to
	// present as a bare "Disconnected" with no hint anything was
	// being held or retried.
	if conn == nil && !inFlight {
		if retryActive {
			data.RetryPending = true
			if secs := time.Until(retryNextAt).Seconds(); secs > 0 {
				data.RetryInSec = int64(secs)
			}
		}
		if ksEnabled && !userStopped {
			data.BlockedByKillSwitch = true
		}
	}

	return &ipc.Response{OK: true, Data: ipc.MarshalData(data)}
}

func (d *Daemon) nextConnectGen() uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.connectGen++
	if d.connectCancel != nil {
		d.connectCancel()
		d.connectCancel = nil
	}
	return d.connectGen
}

func (d *Daemon) isConnectSuperseded(gen uint64) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.connectGen != gen || d.ctx.Err() != nil
}

func (d *Daemon) cmdConnect(params json.RawMessage) *ipc.Response {
	var p ipc.ConnectParams
	if err := json.Unmarshal(params, &p); err != nil {
		return &ipc.Response{
			OK:    false,
			Code:  ipc.CodeInvalidParams,
			Error: fmt.Sprintf("invalid params: %v", err),
		}
	}

	d.mu.RLock()
	servers := d.serverList
	authenticated := d.client.IsAuthenticated()
	d.mu.RUnlock()

	if !authenticated {
		return &ipc.Response{
			OK:    false,
			Code:  ipc.CodeNotAuthenticated,
			Error: "not authenticated",
		}
	}
	if len(servers) == 0 {
		return &ipc.Response{
			OK:    false,
			Code:  ipc.CodeNoServers,
			Error: "no servers loaded",
		}
	}

	// Apply named profile + saved preferred countries before server selection.
	profileName := p.Profile
	// Resolve server selection on a private snapshot; never mutate shared
	// d.cfg here. Concurrent connect requests must not race on Reload/
	// ApplyProfile. doConnect reloads + applies the profile again under
	// connectMu before bringing the tunnel up.
	d.cfgMu.RLock()
	if profileName == "" {
		profileName = d.cfg.DefaultProfile
	}
	sel := *d.cfg
	d.cfgMu.RUnlock()
	sel.Reload()
	applyProfile(&sel, profileName)

	// Find the requested server
	var server *api.LogicalServer
	if p.Server == "fastest" || p.Server == "" {
		server = findServerWithPreferences(servers, profileFilter(&sel, profileName, api.ServerFilter{OnlineOnly: true}), d.userTier(), preferredCountries(&sel))
	} else {
		server = api.FindServerByName(servers, p.Server)
		if server == nil {
			// Try as country code / profile conditions
			server = findServerWithPreferences(servers, profileFilter(&sel, profileName, api.ServerFilter{Country: p.Server, OnlineOnly: true}), d.userTier(), preferredCountries(&sel))
		}
	}

	if server == nil {
		return &ipc.Response{
			OK:    false,
			Code:  ipc.CodeInvalidParams,
			Error: fmt.Sprintf("server not found: %s", p.Server),
		}
	}

	protocol := p.Protocol
	if protocol == "" {
		protocol = sel.Connection.Protocol
	}

	gen := d.nextConnectGen()

	d.mu.Lock()
	d.connectInFlight = true
	d.connectingServer = server.Name
	d.connectingCountry = server.ExitCountry
	d.connectingEntry = server.EntryCountry
	d.lastError = ""
	// A manual connect supersedes the auto-connect supervisor: the
	// supervisor must not later surprise-connect to a *different*
	// server than the one the user just picked. Manual failures
	// surface as Error for the user to retry explicitly.
	d.userStopped = false
	d.autoRetryActive = false
	d.autoRetryNextAt = time.Time{}
	d.autoRetrySince = time.Time{}
	d.autoBackoff = 0
	d.mu.Unlock()

	// Connect in background, return immediately. The doConnect context
	// is derived from d.ctx so daemon shutdown or disconnect cancels it.
	log.Printf("Connecting to %s (%s) profile=%s...", server.Name, server.ExitCountry, profileName)
	go func() {
		err := d.doConnect(server, protocol, gen, profileName)

		// Only the attempt that still owns the current generation may
		// clear or publish state; a superseded connect must not stomp a
		// newer request.
		d.mu.Lock()
		owned := d.connectGen == gen
		if owned {
			d.connectInFlight = false
			d.connectingServer = ""
			d.connectingCountry = ""
			d.connectingEntry = ""
			if err != nil && !errors.Is(err, context.Canceled) {
				d.lastError = err.Error()
			}
		}
		d.mu.Unlock()

		if err == nil || errors.Is(err, context.Canceled) {
			return
		}
		log.Printf("Connect failed: %v", err)
		d.broadcast(&ipc.Event{
			Type: "state-changed",
			Data: ipc.MarshalData(ipc.StateChangedData{
				State: "Error",
				Error: err.Error(),
			}),
		})
	}()

	return &ipc.Response{OK: true, Data: ipc.MarshalData(ipc.ConnectAck{
		Action:       "connect",
		State:        "Connecting",
		Server:       server.Name,
		Country:      server.ExitCountry,
		EntryCountry: server.EntryCountry,
		Protocol:     protocol,
	})}
}

func applyProfile(cfg *config.Config, name string) {
	cfg.ApplyProfile(name)
}

func profileFilter(cfg *config.Config, name string, base api.ServerFilter) api.ServerFilter {
	filter := base
	if name == "" {
		return filter
	}
	profile, ok := cfg.Profiles[name]
	if !ok {
		return filter
	}
	pf := profile.Filters
	if pf.Country != "" && filter.Country == "" {
		filter.Country = pf.Country
	} else if profile.Country != "" && filter.Country == "" {
		filter.Country = profile.Country
	}
	if pf.MinTier != 0 {
		filter.MinTier = pf.MinTier
	}
	if pf.MaxTier != 0 {
		filter.MaxTier = pf.MaxTier
	}
	if pf.Features != 0 {
		filter.Features = pf.Features
	}
	if pf.ExcludeFeatures != 0 {
		filter.ExcludeFeatures = pf.ExcludeFeatures
	}
	filter.OnlineOnly = filter.OnlineOnly || pf.OnlineOnly
	filter.FreeOnly = filter.FreeOnly || pf.FreeOnly
	filter.SecureCore = filter.SecureCore || pf.SecureCore
	filter.P2P = filter.P2P || pf.P2P
	filter.Tor = filter.Tor || pf.Tor
	filter.Streaming = filter.Streaming || pf.Streaming
	if pf.SearchQuery != "" {
		filter.SearchQuery = pf.SearchQuery
	}
	if pf.ExcludeName != "" {
		filter.ExcludeName = pf.ExcludeName
	}
	return filter
}

func preferredCountries(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	out := make([]string, 0, len(cfg.Server.PreferredCountries)+1)
	seen := map[string]bool{}
	for _, country := range cfg.Server.PreferredCountries {
		if country != "" && !seen[country] {
			out = append(out, country)
			seen[country] = true
		}
	}
	if cfg.Server.DefaultCountry != "" && !seen[cfg.Server.DefaultCountry] {
		out = append(out, cfg.Server.DefaultCountry)
	}
	return out
}

func findServerWithPreferences(servers []api.LogicalServer, filter api.ServerFilter, userTier int, preferred []string) *api.LogicalServer {
	if len(preferred) > 0 && filter.Country == "" {
		for _, country := range preferred {
			f := filter
			f.Country = country
			if server := api.FindFastestServer(servers, f, userTier); server != nil {
				return server
			}
		}
	}
	return api.FindFastestServer(servers, filter, userTier)
}

func (d *Daemon) doConnect(server *api.LogicalServer, protocol string, gen uint64, profileName string) error {
	if d.isConnectSuperseded(gen) {
		return context.Canceled
	}

	// Serialize concurrent connect/disconnect operations so overlapping
	// requests cannot race each other into an inconsistent state (F-11 / C-1).
	d.connectMu.Lock()
	defer d.connectMu.Unlock()

	d.mu.Lock()
	if d.connectGen != gen || d.ctx.Err() != nil {
		d.mu.Unlock()
		return context.Canceled
	}
	oldConn := d.conn
	d.conn = nil
	// Cap the initial connect attempt so a stuck handshake or hung
	// TLS dial can't wedge the daemon forever. Derived from d.ctx so
	// daemon shutdown or cmdDisconnect cancels mid-connect.
	ctx, cancel := context.WithTimeout(d.ctx, 2*time.Minute)
	d.connectCancel = cancel
	d.mu.Unlock()

	defer func() {
		cancel()
		d.mu.Lock()
		if d.connectGen == gen {
			d.connectCancel = nil
		}
		d.mu.Unlock()
	}()

	// Disconnect existing if any (outside d.mu)
	if oldConn != nil {
		oldConn.Disconnect()
	}

	// Reload config so we pick up any settings the TUI changed
	// (kill switch, netshield, etc.) since the daemon started. Keep the
	// long connect path on a private snapshot so a concurrent settings
	// reload cannot race us.
	d.cfgMu.Lock()
	d.cfg.Reload()
	if profileName == "" {
		profileName = d.cfg.DefaultProfile
	}
	applyProfile(d.cfg, profileName)
	// Recompute after applyProfile so a profile's `protocol` takes effect
	// unless the caller passed an explicit protocol (which wins).
	if protocol == "" {
		protocol = d.cfg.Connection.Protocol
	}
	cfg := *d.cfg
	d.cfgMu.Unlock()

	dnsBackend, err := network.DetectBackend()
	if err != nil {
		return fmt.Errorf("detect network backend: %w", err)
	}

	kp, err := api.GenerateKeyPair()
	if err != nil {
		return fmt.Errorf("generate keys: %w", err)
	}

	certFeatures := api.CertificateFeatures{
		NetShieldLevel: cfg.Features.NetShield,
		SplitTCP:       cfg.Features.VPNAccelerator,
		RandomNAT:      !cfg.Features.ModerateNAT,
		PortForwarding: cfg.Features.PortForwarding,
	}

	// Wait for the physical network's default route before firing the cert
	// request. Right after a suspend/resume the WiFi link often reports
	// carrier=up within seconds but the IPv4 lease/route can take 45s–2min to
	// return; dialing the pinned API IPs during that window fails with
	// "network is unreachable" and burns the 6s HTTP retry budget, surfacing a
	// confusing "request certificate: max retries exceeded" to the user. This
	// mirrors the reconnect loop's waitForNetwork guard. It returns the instant
	// the route appears (polled every 500ms), so it is not a static delay —
	// 90s only bounds the slow-wake case, leaving headroom in the 2-min connect
	// context for the handshake itself.
	if !vpn.WaitForDefaultRoute(ctx, 90*time.Second) {
		return fmt.Errorf("network not available: no default route after 90s (is WiFi connected?)")
	}

	cert, err := d.client.RequestCert(ctx, kp, certFeatures)
	if err != nil {
		if ctx.Err() != nil {
			return context.Canceled
		}
		return fmt.Errorf("request certificate: %w", err)
	}

	if d.isConnectSuperseded(gen) {
		return context.Canceled
	}

	conn := vpn.NewConnection(d.client, dnsBackend)
	conn.EnableReconnect(cfg.Connection.Reconnect)

	// Wire up event broadcasting
	conn.OnStateChange(func(state vpn.State) {
		payload := ipc.StateChangedData{
			State:        state.String(),
			Server:       server.Name,
			Country:      server.ExitCountry,
			EntryCountry: server.EntryCountry,
		}
		switch state {
		case vpn.StateConnected:
			// A successful (re)connect clears any previous failure so
			// status stops reporting a stale Error.
			d.mu.Lock()
			d.lastError = ""
			d.mu.Unlock()
		case vpn.StateError:
			if info := conn.Info(); info.LastError != nil {
				payload.Error = info.LastError.Error()
				d.mu.Lock()
				d.lastError = payload.Error
				d.mu.Unlock()
			}
		}
		d.broadcast(&ipc.Event{
			Type: "state-changed",
			Data: ipc.MarshalData(payload),
		})
	})
	conn.OnLog(func(msg string) {
		d.broadcast(&ipc.Event{
			Type: "log",
			Data: ipc.MarshalData(ipc.LogData{Message: msg}),
		})
	})

	d.broadcast(&ipc.Event{
		Type: "state-changed",
		Data: ipc.MarshalData(ipc.StateChangedData{
			State:        "Connecting",
			Server:       server.Name,
			Country:      server.ExitCountry,
			EntryCountry: server.EntryCountry,
		}),
	})

	if err := conn.Connect(ctx, server, kp, cert, certFeatures, cfg.Connection.KillSwitch, protocol, cfg.DNS.CustomDNS); err != nil {
		if ctx.Err() != nil {
			_ = conn.Disconnect()
			return context.Canceled
		}
		return err
	}

	// Re-check cancellation/disconnect intent AFTER Connect returns so a
	// cancelled or superseded connection can never publish itself as active.
	if ctx.Err() != nil || d.isConnectSuperseded(gen) {
		_ = conn.Disconnect()
		return context.Canceled
	}

	// F-11 regression guard: after a successful connect, if the user
	// wanted a kill switch, verify it's actually loaded in the kernel.
	if cfg.Connection.KillSwitch {
		if err := vpn.VerifyKillSwitch(); err != nil {
			log.Printf("Kill switch verification failed after connect: %v — tearing down", err)
			conn.Disconnect()
			return fmt.Errorf("kill switch verification failed post-connect: %w", err)
		}
	}

	d.mu.Lock()
	if ctx.Err() != nil || d.connectGen != gen {
		d.mu.Unlock()
		_ = conn.Disconnect()
		return context.Canceled
	}
	d.conn = conn
	d.connectInFlight = false
	d.connectingServer = ""
	d.connectingCountry = ""
	d.connectingEntry = ""
	d.lastError = ""
	d.lastProfile = profileName
	d.startStatsBroadcasterLocked(conn)
	d.mu.Unlock()

	// Reload config from disk before saving so we don't clobber settings
	// changed by the TUI (e.g., kill switch, protocol) with stale values.
	d.cfgMu.Lock()
	d.cfg.Reload()
	d.cfg.Server.LastServer = server.Name
	d.cfg.Server.LastCountry = server.ExitCountry
	d.cfg.AddHistory(server.Name)
	d.cfg.Save()
	d.cfgMu.Unlock()

	return nil
}

func (d *Daemon) cmdDisconnect() *ipc.Response {
	// Invalidate and cancel any in-flight or queued connect attempt first,
	// then wait for its critical section to finish tearing down.
	d.nextConnectGen()

	d.connectMu.Lock()
	defer d.connectMu.Unlock()

	d.mu.Lock()
	d.stopStatsBroadcasterLocked()
	conn := d.conn
	d.conn = nil
	d.connectInFlight = false
	d.connectingServer = ""
	d.connectingCountry = ""
	d.connectingEntry = ""
	d.lastError = ""
	// Explicit user intent to stay disconnected: stop the supervisor
	// so it cannot reconnect seconds later, and mark the kill switch
	// undesired for the reconciler.
	d.stopAutoRetryLocked()
	d.lastProfile = ""
	d.mu.Unlock()

	ack := ipc.DisconnectAck{Action: "disconnect", State: "Disconnected"}

	if conn == nil {
		// No live connection — but orphaned state can still be blackholing
		// the host: pvpn-preboot-killswitch.service loads inet
		// pvpn_killswitch at boot, and if auto-connect then failed before a
		// Connection existed (e.g. certificate verification), nothing ever
		// tore it down. Reporting Disconnected while leaving that table
		// loaded would strand the user with no network and no recourse
		// short of manual nft/ip surgery, so disconnect also runs the
		// unconditional emergency cleanup in that case.
		cleanup := d.emergencyCleanup
		if cleanup == nil {
			cleanup = vpn.EmergencyCleanup
		}
		if err := cleanup(); err != nil {
			d.mu.Lock()
			d.lastError = err.Error()
			d.mu.Unlock()
			return &ipc.Response{
				OK:    false,
				Code:  ipc.CodeDisconnectFailed,
				Error: fmt.Sprintf("emergency cleanup of orphaned kill switch state failed: %v", err),
			}
		}
		return &ipc.Response{OK: true, Data: ipc.MarshalData(ack)}
	}

	if err := conn.Disconnect(); err != nil {
		// The tunnel may be half-torn-down. Record the failure so a
		// polling status shows Error with the real reason instead of a
		// clean Disconnected.
		d.mu.Lock()
		d.lastError = err.Error()
		d.mu.Unlock()
		return &ipc.Response{
			OK:    false,
			Code:  ipc.CodeDisconnectFailed,
			Error: err.Error(),
		}
	}
	return &ipc.Response{OK: true, Data: ipc.MarshalData(ack)}
}

func (d *Daemon) cmdLogin(params json.RawMessage) *ipc.Response {
	var p ipc.LoginParams
	if err := json.Unmarshal(params, &p); err != nil {
		return &ipc.Response{
			OK:    false,
			Code:  ipc.CodeInvalidParams,
			Error: fmt.Sprintf("invalid params: %v", err),
		}
	}

	ctx, cancel := context.WithTimeout(d.ctx, 30*time.Second)
	defer cancel()

	authResp, err := d.client.Login(ctx, p.Username, p.Password)
	if err != nil {
		return &ipc.Response{
			OK:    false,
			Code:  ipc.CodeLoginRequired,
			Error: err.Error(),
		}
	}

	if api.Needs2FA(authResp) {
		if p.TwoFA == "" {
			return &ipc.Response{
				OK:    false,
				Code:  ipc.CodeTwoFARequired,
				Error: "2fa_required",
			}
		}
		if err := d.client.Submit2FA(ctx, p.TwoFA); err != nil {
			return &ipc.Response{
				OK:    false,
				Code:  ipc.CodeTwoFARequired,
				Error: err.Error(),
			}
		}
	}

	// Save session
	session := d.client.GetSession()
	d.store.Save(&session)

	// Load VPN info and servers
	d.noteInitResult(d.initSession())

	d.mu.Lock()
	d.lastError = ""
	d.mu.Unlock()

	// A fresh login is fresh intent to be connected: arm the
	// supervisor so auto-connect proceeds even if this login's init
	// raced a still-warming network (the supervisor retries).
	if d.autoConnectEnabled() {
		d.activateAutoRetry()
	}

	return &ipc.Response{OK: true}
}

func (d *Daemon) cmdServers() *ipc.Response {
	d.mu.RLock()
	servers := d.serverList
	authenticated := d.client.IsAuthenticated()
	d.mu.RUnlock()

	// Return every server the account can access, including offline ones.
	// Clients decide whether to show offline entries (the TUI and the
	// default pvpnctl view both keep online-only). Pre-filtering here made
	// an explicit --all / --online-only distinction impossible.
	filtered := api.FilterServers(servers, api.ServerFilter{}, d.userTier())

	entries := make([]ipc.ServerEntry, 0, len(filtered))
	for _, s := range filtered {
		entries = append(entries, ipc.ServerEntry{
			Name:     s.Name,
			Country:  s.ExitCountry,
			City:     s.City,
			Load:     s.Load,
			Tier:     s.Tier,
			Features: s.Features,
			Online:   s.IsOnline(),
		})
	}

	return &ipc.Response{OK: true, Data: ipc.MarshalData(ipc.ServersData{
		Servers:       entries,
		Authenticated: &authenticated,
		Total:         len(entries),
	})}
}

func (d *Daemon) cmdLogout() *ipc.Response {
	d.nextConnectGen()

	d.connectMu.Lock()
	defer d.connectMu.Unlock()

	// Disconnect first if connected
	d.mu.Lock()
	d.stopStatsBroadcasterLocked()
	conn := d.conn
	d.conn = nil
	d.connectInFlight = false
	d.connectingServer = ""
	d.connectingCountry = ""
	d.connectingEntry = ""
	d.lastError = ""
	d.client.SetSession("", "", "")
	d.vpnInfo = nil
	d.serverList = nil
	// Logout is explicit stop intent: disarm the supervisor so it
	// cannot reconnect (or keep the kill switch desired) afterwards.
	d.stopAutoRetryLocked()
	d.lastProfile = ""
	d.mu.Unlock()

	if conn != nil {
		conn.Disconnect()
	} else {
		// No live connection to tear down — but an orphaned preboot
		// kill switch table may still be holding all traffic, and
		// logout must not strand the host with it (previously logout
		// left the table AND the preboot flag behind, so the next
		// boot reinstated the lockout with no session to connect).
		cleanup := d.emergencyCleanup
		if cleanup == nil {
			cleanup = vpn.EmergencyCleanup
		}
		if err := cleanup(); err != nil {
			log.Printf("Logout: orphaned kill switch cleanup failed: %v", err)
			d.mu.Lock()
			d.lastError = err.Error()
			d.mu.Unlock()
			return &ipc.Response{
				OK:    false,
				Code:  ipc.CodeDisconnectFailed,
				Error: fmt.Sprintf("cleanup of orphaned kill switch state during logout failed: %v", err),
			}
		}
	}

	// Delete session file
	if d.store != nil {
		d.store.Delete()
	}

	d.broadcast(&ipc.Event{
		Type: "state-changed",
		Data: ipc.MarshalData(ipc.StateChangedData{State: "Disconnected"}),
	})

	return &ipc.Response{OK: true}
}

func (d *Daemon) cmdSettings(params json.RawMessage) *ipc.Response {
	// Reload config from disk to pick up TUI changes, then apply any
	// settings that can take effect on a live connection.
	d.cfgMu.Lock()
	oldKS := d.cfg.Connection.KillSwitch
	d.cfg.Reload()
	newKS := d.cfg.Connection.KillSwitch
	d.cfgMu.Unlock()

	// Apply kill switch change to the live connection immediately
	if oldKS != newKS {
		d.mu.RLock()
		conn := d.conn
		d.mu.RUnlock()
		if conn != nil && conn.State() == vpn.StateConnected {
			if err := conn.SetKillSwitch(newKS); err != nil {
				log.Printf("Live kill switch toggle failed: %v", err)
			} else {
				log.Printf("Kill switch %s on live connection", map[bool]string{true: "enabled", false: "disabled"}[newKS])
			}
		} else if conn == nil && !newKS {
			// No live connection to toggle — but an orphaned preboot /
			// runtime table may be holding traffic right now. Turning
			// the kill switch off in settings must lift it immediately,
			// not silently wait for a daemon restart to reconcile.
			vpn.ReconcileKillSwitch(false)
			log.Printf("Kill switch disabled with no live connection — orphaned state cleared")
		}
	}

	d.cfgMu.RLock()
	data := ipc.MarshalData(d.cfg)
	d.cfgMu.RUnlock()
	return &ipc.Response{OK: true, Data: data}
}

func (d *Daemon) userTier() int {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.vpnInfo != nil {
		return d.vpnInfo.VPN.MaxTier
	}
	return 0
}

// onSystemWake is called by the sleep monitor when the system resumes from suspend.
func (d *Daemon) onSystemWake() {
	d.retryInitSessionIfStuck()

	d.mu.RLock()
	conn := d.conn
	d.mu.RUnlock()

	if conn == nil {
		d.nudgeAutoRetry()
		return
	}

	// Signal the connection's monitor/reconnect loop to act immediately
	conn.TriggerReconnect()
}

// onNetworkChange is called by the network monitor when a link state
// or address change is observed on the physical network (F-12 fix).
// Behaves identically to onSystemWake — the connection layer is the
// source of truth for whether a reconnect is actually needed, so we
// just poke wakeCh and let monitorConnection decide.
//
// We also refresh the LAN snapshot before the reconnect check. When
// the physical NIC goes down, the kernel purges LAN routes from our
// VPN table, and when it comes back up it only repopulates main —
// meaning even the "handshake is still healthy, no reconnect needed"
// path needs to reinstall its LAN routes to keep local network
// access working without tearing down the tunnel.
func (d *Daemon) onNetworkChange() {
	d.retryInitSessionIfStuck()

	d.mu.RLock()
	conn := d.conn
	d.mu.RUnlock()

	if conn == nil {
		// No tunnel: a pending auto-connect may be owed (boot race).
		// Pull its next attempt sooner — WiFi joining is exactly the
		// event that makes a previously-unreachable network usable.
		d.nudgeAutoRetry()
		return
	}
	conn.RefreshLANSnapshot()
	conn.TriggerReconnect()
}

// retryInitSessionIfStuck recovers from a startup where the initial
// initSession failed before the network was usable (e.g. preboot kill
// switch + DHCP not yet completed, DNS not ready). In that state the
// daemon kept the saved session but never loaded a server list, and
// would stay that way until the next process restart — every connect
// attempt failing with "no servers loaded (not authenticated?)".
//
// We re-run initSession when:
//   - the session is still authenticated (so we have something to
//     restore), and
//   - serverList is empty (we never got past the initial fetch) OR
//     the last validation failed (initFailed — the cached-list case,
//     where a failed GetVPNInfo previously left the daemon stuck
//     forever because the list was non-empty), and
//   - no VPN is up (we don't want to interfere with a live tunnel).
//
// initSessionMu.TryLock prevents a flurry of WiFi link events from
// stacking up multiple in-flight retries; if one is already running,
// the next event becomes a no-op and the in-flight call will see the
// fresh network state itself.
//
// This is called both from netlink/wake events and from the 1s retry
// loop, so a backoff expiring with no further network events still
// fires. On a successful recovery we arm the auto-connect supervisor
// (which retries patiently on its own schedule) instead of firing a
// single attempt.
func (d *Daemon) retryInitSessionIfStuck() {
	d.mu.RLock()
	needsRetry := d.client.IsAuthenticated() &&
		(len(d.serverList) == 0 || d.initFailed) &&
		d.conn == nil
	nextAttempt := d.initNextAttempt
	d.mu.RUnlock()
	if !needsRetry {
		return
	}

	// Pacing gate. Netlink events are not a signal that anything has
	// changed at Proton's end — on a laptop they fire continuously from
	// WiFi roaming, powersave carrier flaps, DHCP renewals, IPv6
	// privacy-address rotation and container veth churn. Retrying a
	// failed init on every one of them is what turned a single 429 into
	// a permanent one.
	if !nextAttempt.IsZero() && time.Now().Before(nextAttempt) {
		return
	}

	// If the API client is already parked in a rate-limit cooldown there
	// is nothing to gain by starting an attempt that cannot send.
	if remaining := d.client.RateLimitedFor(); remaining > 0 {
		return
	}

	if !d.initSessionMu.TryLock() {
		return
	}
	go func() {
		defer d.initSessionMu.Unlock()

		// Re-check under the lock: the attempt we queued behind may have
		// already succeeded, making this one redundant.
		d.mu.RLock()
		stillStuck := (len(d.serverList) == 0 || d.initFailed) && d.conn == nil
		d.mu.RUnlock()
		if !stillStuck {
			return
		}

		log.Printf("Bootstrap recovery: re-running initSession (no servers loaded)")
		d.noteInitResult(d.initSession())

		d.mu.RLock()
		recovered := len(d.serverList) > 0 && d.conn == nil && !d.initFailed
		d.mu.RUnlock()
		if recovered && d.autoConnectEnabled() {
			d.activateAutoRetry()
		}
	}()
}

func (d *Daemon) broadcast(evt *ipc.Event) {
	d.clientsMu.RLock()
	snapshot := make([]*clientState, 0, len(d.clients))
	for _, cs := range d.clients {
		snapshot = append(snapshot, cs)
	}
	d.clientsMu.RUnlock()

	for _, cs := range snapshot {
		select {
		case <-cs.done:
		case cs.events <- evt:
		default:
			// Unresponsive client: close without blocking broadcast or other clients.
			cs.close()
		}
	}
}

func (d *Daemon) startStatsBroadcasterLocked(conn *vpn.Connection) {
	d.stopStatsBroadcasterLocked()
	ctx, cancel := context.WithCancel(d.ctx)
	d.statsCancel = cancel
	go d.broadcastStats(ctx, conn)
}

func (d *Daemon) stopStatsBroadcasterLocked() {
	if d.statsCancel != nil {
		d.statsCancel()
		d.statsCancel = nil
	}
}

func (d *Daemon) broadcastStats(ctx context.Context, conn *vpn.Connection) {
	ticker := time.NewTicker(statsBroadcastInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.mu.RLock()
			active := d.conn
			d.mu.RUnlock()

			if active == nil || active != conn {
				return
			}

			// During reconnection, keep the goroutine alive but skip stats.
			// This prevents the goroutine from exiting permanently when the
			// connection temporarily enters Reconnecting/Connecting state.
			if conn.State() != vpn.StateConnected {
				continue
			}

			stats, err := conn.Stats()
			if err != nil {
				continue
			}

			d.broadcast(&ipc.Event{
				Type: "stats-update",
				Data: ipc.MarshalData(ipc.StatsUpdateData{
					RxBytes:   stats.RxBytes,
					TxBytes:   stats.TxBytes,
					Handshake: stats.LastHandshake.Unix(),
				}),
			})
		}
	}
}
