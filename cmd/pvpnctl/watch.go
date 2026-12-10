package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/YourDoritos/pvpn/internal/ipc"
)

type statsOutput struct {
	RxBytes        int64 `json:"rx_bytes"`
	TxBytes        int64 `json:"tx_bytes"`
	HandshakeEpoch int64 `json:"handshake_epoch"`
}

type streamEvent struct {
	SchemaVersion int         `json:"schema_version"`
	Type          string      `json:"type"`
	Data          interface{} `json:"data"`
}

// cmdWatch streams status and stats as one JSON object per line. It exits
// non-zero only when the daemon connection is lost, and never writes a
// one-shot error envelope into the stream.
func (a *app) cmdWatch(client *ipc.Client, args []string) *cliError {
	if len(args) > 0 {
		return usageError("watch takes no arguments")
	}

	// EventHandler runs on the IPC read loop. It must never block: a
	// blocked handler also blocks responses to our own status requests.
	events := make(chan *ipc.Event, 256)
	client.SetEventHandler(func(evt *ipc.Event) {
		select {
		case events <- evt:
		default:
			// Backpressure: drop rather than deadlock the reader.
		}
	})

	var writeMu sync.Mutex
	writeErr := make(chan error, 1)
	var lastState atomic.Value
	lastState.Store("")

	writeEvent := func(typ string, data interface{}) {
		writeMu.Lock()
		defer writeMu.Unlock()

		if out, ok := data.(statusOutput); ok {
			lastState.Store(out.State)
		}

		var err error
		if a.opts.Format == "template" {
			var buf bytes.Buffer
			if err = renderTemplate(&buf, a.opts.Template, typ, data); err != nil {
				select {
				case writeErr <- err:
				default:
				}
				return
			}
			if buf.Len() == 0 || buf.Bytes()[buf.Len()-1] != '\n' {
				buf.WriteByte('\n')
			}
			_, err = a.out.Write(buf.Bytes())
		} else {
			err = emitJSON(a.out, streamEvent{
				SchemaVersion: schemaVersion,
				Type:          typ,
				Data:          data,
			})
		}
		if err != nil {
			select {
			case writeErr <- err:
			default:
			}
		}
	}

	// Seed the stream with the current status so the consumer does not
	// have to wait for the next daemon event.
	st, err := client.Status()
	if err != nil {
		e := fromIPC(err)
		e.Silent = true
		return e
	}
	writeEvent("status", buildStatusOutput(st))
	if canonicalState(st.State) == "Connected" {
		writeEvent("stats", statsOutput{
			RxBytes:        st.RxBytes,
			TxBytes:        st.TxBytes,
			HandshakeEpoch: st.Handshake,
		})
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	var fetching atomic.Bool

	// The daemon emits Connected from inside conn.Connect, before it has
	// published the connection object to cmdStatus. A status fetch can
	// therefore race and briefly see Connecting. Retry once for that
	// specific transition; stats-driven reconciliation below covers any
	// remaining gap.
	triggerStatusFetch := func(eventState string) {
		if !fetching.CompareAndSwap(false, true) {
			return
		}
		go func() {
			defer fetching.Store(false)
			full, ferr := client.Status()
			if ferr != nil {
				return
			}
			out := buildStatusOutput(full)
			writeEvent("status", out)
			if eventState == "Connected" && out.State == "Connecting" {
				time.Sleep(150 * time.Millisecond)
				if again, aerr := client.Status(); aerr == nil {
					writeEvent("status", buildStatusOutput(again))
				}
			}
		}()
	}

	for {
		select {
		case werr := <-writeErr:
			return &cliError{Exit: exitRuntime, Code: ipc.CodeRuntimeError, Message: "write output: " + werr.Error(), Silent: true}
		case <-client.Done():
			return &cliError{Exit: exitDaemonUnavailable, Code: ipc.CodeDaemonUnavailable, Message: "daemon connection closed", Silent: true}
		case <-sigCh:
			return nil
		case evt := <-events:
			switch evt.Type {
			case "stats-update":
				var sd ipc.StatsUpdateData
				if json.Unmarshal(evt.Data, &sd) != nil {
					continue
				}
				// Stats only flow while connected. If the last status line
				// is stale (the connect race above, or a dropped event),
				// use the stats tick to reconcile it.
				if ls, _ := lastState.Load().(string); ls != "Connected" {
					triggerStatusFetch("Connected")
				}
				writeEvent("stats", statsOutput{
					RxBytes:        sd.RxBytes,
					TxBytes:        sd.TxBytes,
					HandshakeEpoch: sd.Handshake,
				})
			case "state-changed":
				// The event payload is partial. Coalesce a full status
				// fetch so every status line matches the one-shot schema.
				var sc ipc.StateChangedData
				_ = json.Unmarshal(evt.Data, &sc)
				triggerStatusFetch(canonicalState(sc.State))
			}
		}
	}
}
