package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// thermalRig drives a ThermalHandler with a clock the test moves and records
// every level sent to the player.
type thermalRig struct {
	h       *ThermalHandler
	clock   time.Time
	signals []bool
	fail    error
}

func newThermalRig() *thermalRig {
	r := &thermalRig{clock: time.Unix(1_800_000_000, 0)}
	r.h = NewThermalHandler(zap.NewNop(), func(_ context.Context, active bool) error {
		if r.fail != nil {
			return r.fail
		}
		r.signals = append(r.signals, active)
		return nil
	})
	r.h.now = func() time.Time { return r.clock }
	return r
}

// sample feeds one reading and then lets the given time pass.
func (r *thermalRig) sample(cpu float64, dimm *TempMetrics, then time.Duration) {
	r.h.check(context.Background(), cpu, dimm)
	r.clock = r.clock.Add(then)
}

func dimmAt(current float64) *TempMetrics {
	return &TempMetrics{CurrentTemperature: current, CriticalTemperature: 85}
}

func TestThermalHoldFollowsTheDIMMsOwnLimit(t *testing.T) {
	r := newThermalRig()
	r.sample(60, dimmAt(60), 2*time.Second)
	require.Equal(t, []bool{false}, r.signals, "a fresh watchdog clears a hold a previous one may have left")

	r.sample(67, dimmAt(84.75), 20*time.Second)
	require.Len(t, r.signals, 1, "below its limit the module is not hot, however long, and a cool CPU does not hide it")

	r.sample(67, dimmAt(85), 6*time.Second)
	r.sample(67, dimmAt(85.5), 6*time.Second)
	require.Len(t, r.signals, 1, "the limit must be held for ten seconds first")
	r.sample(67, dimmAt(85.5), 2*time.Second)
	require.Equal(t, []bool{false, true}, r.signals)

	r.sample(55, dimmAt(80), 2*time.Second)
	r.sample(55, dimmAt(75.25), 2*time.Second)
	require.Equal(t, []bool{false, true, true, true}, r.signals, "the hold is reaffirmed until the module is ten degrees under its limit")

	r.sample(55, dimmAt(74.75), 2*time.Second)
	r.sample(55, dimmAt(70), 2*time.Second)
	require.Equal(t, []bool{false, true, true, true, false}, r.signals, "one release, not one per sample")

	r.sample(55, dimmAt(86), 2*time.Second)
	require.Len(t, r.signals, 5, "a new hot spell needs its own ten seconds")
}

func TestThermalHoldUsesTheLimitTheSensorReports(t *testing.T) {
	r := newThermalRig()
	hot := &TempMetrics{CurrentTemperature: 90, CriticalTemperature: 95}
	r.sample(60, hot, 30*time.Second)
	r.sample(60, hot, 2*time.Second)
	require.Equal(t, []bool{false}, r.signals, "90 C is under this module's 95 C limit")

	hot = &TempMetrics{CurrentTemperature: 95, CriticalTemperature: 95}
	r.sample(60, hot, 11*time.Second)
	r.sample(60, hot, 2*time.Second)
	require.Equal(t, []bool{false, true}, r.signals)
}

func TestThermalHoldIgnoresADIMMItCannotJudge(t *testing.T) {
	for name, dimm := range map[string]*TempMetrics{
		"no reading": nil,
		"no limit":   {CurrentTemperature: 120},
	} {
		t.Run(name, func(t *testing.T) {
			r := newThermalRig()
			r.sample(60, dimm, 11*time.Second)
			r.sample(60, dimm, 11*time.Second)
			r.sample(60, dimm, 2*time.Second)
			require.Equal(t, []bool{false}, r.signals, "no hold without both a temperature and a limit")
		})
	}
}

func TestThermalHoldEndsWhenTheDIMMReadingIsLost(t *testing.T) {
	r := newThermalRig()
	r.sample(60, dimmAt(86), 11*time.Second)
	r.sample(60, dimmAt(86), 2*time.Second)
	require.Equal(t, []bool{false, true}, r.signals)

	r.sample(60, nil, 2*time.Second)
	require.Equal(t, []bool{false, true, false}, r.signals, "a lost sensor must not blank the screen for good")

	r.sample(60, dimmAt(86), 2*time.Second)
	require.Len(t, r.signals, 3, "back, still hot: timed again from the start")
	r.sample(60, dimmAt(86), 10*time.Second)
	r.sample(60, dimmAt(86), 2*time.Second)
	require.Equal(t, []bool{false, true, false, true}, r.signals)
}

func TestThermalHoldKeepsTheCPUFallback(t *testing.T) {
	r := newThermalRig()
	r.sample(94, nil, 11*time.Second)
	r.sample(90, nil, 2*time.Second)
	r.sample(94, nil, 2*time.Second)
	require.Equal(t, []bool{false}, r.signals, "a dip before the hold restarts the ten seconds")

	r.sample(94, nil, 11*time.Second)
	r.sample(94, nil, 2*time.Second)
	r.sample(90, nil, 2*time.Second)
	require.Equal(t, []bool{false, true, true}, r.signals, "held between 88 and 93 C")
	r.sample(87, nil, 2*time.Second)
	require.Equal(t, []bool{false, true, true, false}, r.signals)
}

func TestThermalHoldStaysWhileEitherPartIsHot(t *testing.T) {
	r := newThermalRig()
	r.sample(94, dimmAt(86), 11*time.Second)
	r.sample(94, dimmAt(86), 2*time.Second)
	require.Equal(t, []bool{false, true}, r.signals)

	r.sample(60, dimmAt(80), 2*time.Second)
	require.Equal(t, []bool{false, true, true}, r.signals, "the CPU cooled, the module has not")
	r.sample(60, dimmAt(74), 2*time.Second)
	require.Equal(t, []bool{false, true, true, false}, r.signals)
}

func TestThermalHoldRetriesAClearThePlayerDidNotTake(t *testing.T) {
	r := newThermalRig()
	r.fail = errors.New("player not running")
	r.sample(60, dimmAt(60), 2*time.Second)
	r.sample(60, dimmAt(60), 2*time.Second)
	require.Empty(t, r.signals)

	r.fail = nil
	r.sample(60, dimmAt(60), 2*time.Second)
	r.sample(60, dimmAt(60), 2*time.Second)
	require.Equal(t, []bool{false}, r.signals, "retried until confirmed, then left alone")
}

func TestSysMetricsPayloadDecodesTheDIMM(t *testing.T) {
	t.Parallel()

	// The object feral-sys-monitord's metric package encodes.
	var with SysMetrics
	require.NoError(t, json.Unmarshal([]byte(`{"cpu":{"current_temperature":67},"dimm":{"current_temperature":80.25,"critical_temperature":85}}`), &with))
	require.Equal(t, &TempMetrics{CurrentTemperature: 80.25, CriticalTemperature: 85}, with.DIMM)

	// An older sys-monitord, or a unit with no module sensor.
	var without SysMetrics
	require.NoError(t, json.Unmarshal([]byte(`{"cpu":{"current_temperature":67}}`), &without))
	require.Nil(t, without.DIMM)
}
