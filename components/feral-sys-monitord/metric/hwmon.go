package metric

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const hwmonRoot = "/sys/class/hwmon"

// TempMetrics is one part's temperature next to the critical limit its own
// sensor reports, both in Celsius. CriticalTemperature is 0 when the sensor
// gives none; consumers must then treat the part as having no known limit
// rather than compare against zero.
type TempMetrics struct {
	CurrentTemperature  float64 `json:"current_temperature"`
	CriticalTemperature float64 `json:"critical_temperature"`
}

// hwmonReadings is one pass over the kernel's hwmon chips. A nil field means
// the chip was absent or unreadable in this pass. Callers publish that as
// "no reading", never as the previous value: feral-watchdog holds playback on
// the DIMM reading, and a stale hot value would hold it forever.
type hwmonReadings struct {
	cpu  *float64
	gpu  *float64
	dimm *TempMetrics
	nvme *TempMetrics
}

// readHwmon reads temperatures straight from sysfs, by chip name:
//
//   - k10temp temp1 is Tctl, the value the SoC firmware regulates.
//   - amdgpu temp1 is the GPU edge sensor on the same die.
//   - spd5118 is the sensor in a DDR5 module's SPD hub. The memory is the
//     part with the least thermal margin on the FF1 and nothing else guards
//     it: the board's fan follows the CPU, and the SoC's GPU heats the module
//     through memory traffic while the CPU stays cool
//     (docs/evidence/factory-aging-thermal-20261209).
//   - nvme temp1 is the drive's composite temperature.
//
// With several modules or drives the hottest one is reported, with its own
// critical limit.
func readHwmon(root string) hwmonReadings {
	var r hwmonReadings
	dirs, _ := filepath.Glob(filepath.Join(root, "hwmon*"))
	for _, dir := range dirs {
		name, err := os.ReadFile(filepath.Join(dir, "name")) //nolint:gosec // G304: fixed file under a globbed sysfs directory.
		if err != nil {
			continue
		}
		current, err := readMilliCelsius(filepath.Join(dir, "temp1_input"))
		if err != nil {
			continue
		}
		switch strings.TrimSpace(string(name)) {
		case "k10temp":
			r.cpu = &current
		case "amdgpu":
			r.gpu = &current
		case "spd5118":
			r.dimm = hotter(r.dimm, current, dir)
		case "nvme":
			r.nvme = hotter(r.nvme, current, dir)
		}
	}
	return r
}

func hotter(have *TempMetrics, current float64, dir string) *TempMetrics {
	if have != nil && have.CurrentTemperature >= current {
		return have
	}
	// A missing or unreadable limit stays 0, which consumers read as "none".
	crit, _ := readMilliCelsius(filepath.Join(dir, "temp1_crit"))
	return &TempMetrics{CurrentTemperature: current, CriticalTemperature: crit}
}

func readMilliCelsius(path string) (float64, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: fixed file under a globbed sysfs directory.
	if err != nil {
		return 0, err
	}
	milli, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse %s: %w", path, err)
	}
	return float64(milli) / 1000, nil
}
