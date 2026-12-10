package main

import (
	"fmt"

	"github.com/YourDoritos/pvpn/internal/ipc"
)

// Exit codes are part of pvpnctl's public contract.
const (
	exitOK                = 0
	exitRuntime           = 1
	exitUsage             = 2
	exitDaemonUnavailable = 3
	exitAuth              = 4
)

// cliError carries both the process exit code and the stable error code
// emitted in the JSON error envelope.
type cliError struct {
	Exit    int
	Code    string
	Message string
	// Silent suppresses the stdout error envelope. Long-running stream
	// commands (watch) use it so a terminal failure is not mistaken for
	// another NDJSON record.
	Silent bool
}

func (e *cliError) Error() string { return e.Message }

func usageError(format string, args ...interface{}) *cliError {
	return &cliError{Exit: exitUsage, Code: ipc.CodeInvalidParams, Message: fmt.Sprintf(format, args...)}
}

func runtimeError(format string, args ...interface{}) *cliError {
	return &cliError{Exit: exitRuntime, Code: ipc.CodeRuntimeError, Message: fmt.Sprintf(format, args...)}
}

func notAuthenticatedError() *cliError {
	return &cliError{Exit: exitAuth, Code: ipc.CodeNotAuthenticated, Message: "not authenticated"}
}

func daemonError(err error) *cliError {
	return &cliError{Exit: exitDaemonUnavailable, Code: ipc.CodeDaemonUnavailable, Message: err.Error()}
}

// fromIPC maps a daemon ProtocolError to the documented exit code.
func fromIPC(err error) *cliError {
	// A lost or unreachable socket is a daemon failure, not a command
	// failure, regardless of which command was running.
	if ipc.IsUnavailable(err) {
		return &cliError{
			Exit:    exitDaemonUnavailable,
			Code:    ipc.CodeDaemonUnavailable,
			Message: err.Error(),
		}
	}

	code := ipc.ErrorCode(err)
	if code == "" {
		code = ipc.CodeRuntimeError
	}

	exit := exitRuntime
	switch code {
	case ipc.CodeInvalidParams, ipc.CodeUnknownCommand:
		exit = exitUsage
	case ipc.CodeNotAuthenticated, ipc.CodeLoginRequired, ipc.CodeTwoFARequired:
		exit = exitAuth
	case ipc.CodeDaemonUnavailable:
		exit = exitDaemonUnavailable
	}
	return &cliError{Exit: exit, Code: code, Message: err.Error()}
}
