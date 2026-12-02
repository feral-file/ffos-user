package main

import (
	"context"
	"encoding/json"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/commandrouter"
	"github.com/feral-file/ffos-user/components/feral-controld/config"
	"github.com/feral-file/ffos-user/components/feral-controld/control"
	"github.com/feral-file/ffos-user/components/feral-controld/controlgate"
	"github.com/feral-file/ffos-user/components/feral-controld/devicectl"
	"github.com/feral-file/ffos-user/components/feral-controld/hub"
	"github.com/feral-file/ffos-user/components/feral-controld/mediator"
	"github.com/feral-file/ffos-user/components/feral-controld/relayer"
	"github.com/feral-file/ffos-user/components/feral-controld/screenshot"
	"github.com/feral-file/ffos-user/components/feral-controld/status"
	"github.com/feral-file/ffos-user/components/feral-controld/statusform"
	"github.com/feral-file/ffos-user/components/feral-controld/ws"
)

// controlWiring is the feral-file#3551 control protocol as built for one
// daemon run (docs/ff1-control-v1.md). nil means the protocol is off and
// every transport is wired exactly as before: no authority, no wrappers, no
// policy.
type controlWiring struct {
	auth *control.Authority
	// v2 is the relay v2 carrier on the device-ID channel; nil when this
	// device does not dial v2. It is dialed in every state: it carries the
	// "show your code" request of an ownerless device and envelopes from
	// Play sites (spec §10). v2Keyed is the carrier on the keyed channel,
	// thumb(devSig), the only one ff-app and ff-cli use; it is set with v2
	// unless the authority has no identity to derive it from (locked).
	// Both feed v2Gate with the same route. See relay_v2.go for what
	// "v2 connected" means with two carriers.
	v2      relayer.Relayer
	v2Keyed relayer.Relayer
	v2Gate  *controlgate.RelayV2
	// forms is the player_status opt-in (feral-file#3597 step 2): written by
	// the router's setStatusForm, read by every sealing path. One registry
	// per daemon run, in memory only, so a restart puts every controller
	// back on the full form until it opts in again.
	forms *statusform.Registry
}

// statusForms returns the player_status opt-in registry, nil when the
// protocol is off (no sealed traffic, and setStatusForm needs a principal).
func (c *controlWiring) statusForms() *statusform.Registry {
	if c == nil {
		return nil
	}
	return c.forms
}

// unknownDeviceID stands in when the hostname cannot be read but control
// state forces the protocol on: every envelope then fails its dev check, and
// the plaintext policy still applies. Failing closed beats starting open.
const unknownDeviceID = "FF1-UNKNOWN"

// newControlWiring decides whether the protocol runs and builds it.
//
// The decision FAILS CLOSED (spec §8). controld.json is replaced on every
// full-image OTA from a release-level secret, so config alone must never be
// able to switch a device back to open:
//   - control state on disk (the directory, its staging dir, or the
//     retirement tombstone; anything Stat cannot rule out counts) forces the
//     protocol on, whatever control.enabled says or whether it parsed;
//   - control.enabled only decides whether a device WITHOUT control state
//     starts the protocol (creates its identity, offers invitations).
func newControlWiring(cfg config.ControlConfig, deviceID, dir string, fsys control.FS, logger *zap.Logger) *controlWiring {
	hasState := control.StateExists(fsys, dir)
	if !hasState && !cfg.Enabled {
		return nil
	}
	if hasState && !cfg.Enabled {
		logger.Warn("Control state exists on disk; running the control protocol although control.enabled is off",
			zap.Bool("config_malformed", cfg.Malformed))
	}
	if deviceID == "" {
		if !hasState {
			logger.Error("Control protocol enabled but the hostname is unreadable; not starting it")
			return nil
		}
		logger.Error("Hostname unreadable; control state forces the protocol on with an unknown device id (envelopes will fail)")
		deviceID = unknownDeviceID
	}
	auth, err := control.New(control.Config{Dir: dir, DeviceID: deviceID, FS: fsys})
	if err != nil {
		// Only a programming error (empty DeviceID) gets here.
		logger.Error("Control protocol could not start", zap.Error(err))
		return nil
	}
	// The boot line the fleet count reads (plan §3.1): one per start.
	st := auth.Status()
	fields := []zap.Field{zap.String("control_state", string(st.State)),
		zap.Bool("control_enabled_config", cfg.Enabled), zap.Bool("control_state_on_disk", hasState)}
	if st.Profile != nil {
		fields = append(fields, zap.String("control_gen", st.Profile.Gen))
	}
	if lockErr := auth.LockErr(); lockErr != nil {
		logger.Error("Control protocol state is locked; envelopes refused until factory reset",
			append(fields, zap.Error(lockErr))...)
	} else {
		logger.Info("Control protocol state", fields...)
	}
	if derr := auth.Store().DisplayErr(); derr != nil {
		// Display grants only (spec §8): the device runs on; delete the file
		// or factory-reset to recover.
		logger.Warn("Display grant store unreadable; display grants disabled until the file is removed",
			zap.Error(derr))
	}
	if lerr := auth.Store().LANErr(); lerr != nil {
		// Fail safe (spec §8 lan.json): LAN plaintext stays closed until the
		// owner sends setLanControl, which rewrites the file.
		logger.Warn("LAN control switch unreadable; LAN plaintext closed until the owner sets it",
			zap.Error(lerr))
	}
	status.SetControlStatusSource(func() any { return auth.Status() })
	return &controlWiring{auth: auth, forms: statusform.NewRegistry(nil)}
}

// setTransports reports the configured transports in the §11 status block:
// the LAN hub always, the legacy relayer when it has an endpoint, and the v2
// relay when this device dials it.
func (c *controlWiring) setTransports(legacyRelayer bool) {
	if c == nil {
		return
	}
	ts := []string{control.TransportLAN}
	if legacyRelayer {
		ts = append(ts, control.TransportRelayer)
	}
	if c.v2 != nil {
		ts = append(ts, control.TransportRelayV2)
	}
	c.auth.SetTransports(ts)
}

// notificationHandles returns the relayer and WebSocket handles notification
// producers should use: sealing wrappers when the protocol is on, the raw
// handles otherwise.
func (c *controlWiring) notificationHandles(r relayer.Relayer, w ws.WS, logger *zap.Logger) (relayer.Relayer, ws.WS) {
	if c == nil {
		return r, w
	}
	wrapped := controlgate.WrapRelayer(r, c.auth, logger)
	wrapped.V2Connected = c.v2AnyConnected
	wrapped.NotifyV2 = func(typ string, body json.RawMessage, snapshot bool) bool {
		return c.v2Gate != nil && c.v2Gate.Publish(typ, body, snapshot)
	}
	wrapped.Forms = c.forms
	wrappedWS := controlgate.WrapWS(w, c.auth, logger)
	wrappedWS.Forms = c.forms
	return wrapped, wrappedWS
}

// wire plugs the gate into the hub, the mediator and the executor.
func (c *controlWiring) wire(ctx context.Context, handler commandrouter.Handler, r relayer.Relayer, w ws.WS,
	h hub.Hub, m mediator.Mediator, executor devicectl.Executor, screen screenshot.Capturer, logger *zap.Logger) {
	if c == nil {
		return
	}
	gate := controlgate.New(c.auth, handler, logger)
	gate.SetScreenshotCapturer(screen)
	publisher := controlgate.NewPublisher(r, w, logger)
	gate.SetPublisher(publisher)
	gates := []*controlgate.Gate{gate}
	if c.v2 != nil {
		v2Gate := controlgate.New(c.auth, handler, logger)
		gates = append(gates, v2Gate)
		c.v2Gate = controlgate.NewRelayV2(v2Gate)
		c.v2Gate.SetStatusForms(c.forms)
		v2Gate.SetPublisher(publisher)
		publisher.SetRelayV2(c.v2Gate)
		// Revocations and reactivations on the LAN or legacy relayer retire
		// v2 bindings too (§9).
		c.v2Gate.Watch(gate)
		// Both carriers feed the one v2 gate. A binding is keyed by the
		// peer of one socket generation, so the two never collide.
		for _, v2 := range c.v2Carriers() {
			v2.OnRelayerMessage(c.v2Gate.Handle)
			if lifecycle, ok := v2.(interface{ SetPeerDisconnectHandler(func(relayer.Peer)) }); ok {
				lifecycle.SetPeerDisconnectHandler(c.v2Gate.Disconnected)
			}
			go func() {
				if err := v2.RetryableConnect(ctx); err != nil && ctx.Err() == nil {
					logger.Warn("V2 carrier connection failed", zap.Error(err))
				}
			}()
			go func() { <-ctx.Done(); v2.Close() }()
		}
	}
	if sink, ok := h.(interface{ SetControl(hub.ControlGate) }); ok {
		sink.SetControl(gate)
	} else {
		logger.Error("Hub does not accept the control gate; LAN control disabled")
	}
	if sink, ok := m.(interface{ SetControl(mediator.ControlGate) }); ok {
		sink.SetControl(gate)
	} else {
		logger.Error("Mediator does not accept the control gate; relayer control disabled")
	}
	if ex, ok := executor.(interface {
		SetControl(devicectl.ControlClaim)
		ControlOwnerEnrolled()
		ControlReleased()
	}); ok {
		ex.SetControl(controlgate.ClaimQR{Auth: c.auth, LANHost: controlgate.DefaultRouteIPv4})
		// A first owner may enroll on any route, v2 included (§5.1), so
		// every gate takes the claim QR down.
		for _, g := range gates {
			g.SetOwnerEnrolledHook(ex.ControlOwnerEnrolled)
			g.SetReleasedHook(ex.ControlReleased)
		}
	} else {
		logger.Error("Executor does not accept the control claim; invitation QR and retire disabled")
	}
	if c.v2Gate != nil {
		// Unwired, the v2 gate refuses the request (see SetShowCodeHook).
		if ex, ok := executor.(interface {
			RelayShowCode() (reply any, done func(), code string)
		}); ok {
			c.v2Gate.SetShowCodeHook(ex.RelayShowCode)
		} else {
			logger.Error("Executor has no relay show-code precheck; the request stays refused on v2")
		}
	}
}

// controlStateName is the control_state gauge label: the authority's state,
// or "off" when the control protocol is not running on this device.
func (c *controlWiring) controlStateName() string {
	if c == nil || c.auth == nil {
		return "off"
	}
	return string(c.auth.Status().State)
}
