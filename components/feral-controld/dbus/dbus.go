package dbus

import (
	"context"

	"github.com/feral-file/godbus"
)

const (
	NAME string = "com.feralfile.controld"

	// INTERFACE and PATH are controld's own identity on the bus (as opposed
	// to the MONITORD_* constants below, which name a signal controld and
	// feral-watchdog both CONSUME from feral-sys-monitord). controld emits no
	// signal today.
	INTERFACE godbus.Interface = godbus.Interface(NAME)
	PATH      godbus.Path      = "/com/feralfile/controld"

	MONITORD_INTERFACE                      godbus.Interface = "com.feralfile.sysmonitord"
	MONITORD_PATH                           godbus.Path      = "/com/feralfile/sysmonitord"
	MONITORD_NAME                           string           = "com.feralfile.sysmonitord"
	MONITORD_METHOD_GET_CONNECTIVITY_STATUS godbus.Member    = "GetConnectivityStatus"
	MONITORD_EVENT_SYSMETRICS               godbus.Member    = "sysmetrics"
	MONITORD_EVENT_CONNECTIVITY_CHANGE      godbus.Member    = "connectivity_change"
)

//go:generate mockgen -source=dbus.go -destination=../mocks/dbus.go -package=mocks -mock_names=DBus=MockDBus
type DBus interface {
	Start() error
	Stop() error
	Export(obj interface{}, path godbus.Path, iface godbus.Interface) error
	Call(ctx context.Context, name string, path godbus.Path, iface godbus.Interface, method godbus.Member, args ...any) ([]any, error)
	// Send emits a signal on the session bus under controld's own identity
	// (INTERFACE/PATH above) — the outbound counterpart to Call/OnBusSignal,
	// which are both inbound. Its one caller (the cdp_stuck report,
	// ffos-user#356) went with the CDP client; nothing emits today.
	Send(payload godbus.DBusPayload) error
	OnBusSignal(handler godbus.BusSignalHandler)
	RemoveBusSignal(handler godbus.BusSignalHandler)
}
