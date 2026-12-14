package metric

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeChip lays out one hwmon chip the way sysfs does: a directory with a
// name file and one file per attribute.
func writeChip(t *testing.T, root, dir, name string, attrs map[string]string) {
	t.Helper()
	path := filepath.Join(root, dir)
	if err := os.MkdirAll(path, 0o750); err != nil {
		t.Fatal(err)
	}
	attrs["name"] = name
	for file, value := range attrs {
		if err := os.WriteFile(filepath.Join(path, file), []byte(value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReadHwmonReadsEachPartByChipName(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// The values the bench FF1 showed, in sysfs's millidegrees.
	writeChip(t, root, "hwmon0", "acpitz", map[string]string{"temp1_input": "20000"})
	writeChip(t, root, "hwmon1", "nvme", map[string]string{"temp1_input": "42850", "temp1_crit": "94850"})
	writeChip(t, root, "hwmon2", "k10temp", map[string]string{"temp1_input": "60125"})
	writeChip(t, root, "hwmon3", "spd5118", map[string]string{"temp1_input": "53500", "temp1_crit": "85000"})
	writeChip(t, root, "hwmon4", "amdgpu", map[string]string{"temp1_input": "57000"})

	r := readHwmon(root)

	if r.cpu == nil || *r.cpu != 60.125 {
		t.Fatalf("cpu = %v, want 60.125", r.cpu)
	}
	if r.gpu == nil || *r.gpu != 57 {
		t.Fatalf("gpu = %v, want 57", r.gpu)
	}
	if r.dimm == nil || *r.dimm != (TempMetrics{CurrentTemperature: 53.5, CriticalTemperature: 85}) {
		t.Fatalf("dimm = %+v, want 53.5 with limit 85", r.dimm)
	}
	if r.nvme == nil || *r.nvme != (TempMetrics{CurrentTemperature: 42.85, CriticalTemperature: 94.85}) {
		t.Fatalf("nvme = %+v, want 42.85 with limit 94.85", r.nvme)
	}
}

func TestReadHwmonReportsTheHottestModuleWithItsOwnLimit(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeChip(t, root, "hwmon3", "spd5118", map[string]string{"temp1_input": "61000", "temp1_crit": "85000"})
	writeChip(t, root, "hwmon4", "spd5118", map[string]string{"temp1_input": "78750", "temp1_crit": "95000"})
	writeChip(t, root, "hwmon5", "spd5118", map[string]string{"temp1_input": "70000", "temp1_crit": "85000"})

	r := readHwmon(root)

	if r.dimm == nil || *r.dimm != (TempMetrics{CurrentTemperature: 78.75, CriticalTemperature: 95}) {
		t.Fatalf("dimm = %+v, want the 78.75 module with its limit 95", r.dimm)
	}
}

func TestReadHwmonLeavesOutWhatItCannotRead(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// A module whose temperature cannot be parsed, a drive with no limit
	// file, and no CPU or GPU chip at all.
	writeChip(t, root, "hwmon0", "spd5118", map[string]string{"temp1_input": "", "temp1_crit": "85000"})
	writeChip(t, root, "hwmon1", "nvme", map[string]string{"temp1_input": "40000"})

	r := readHwmon(root)

	if r.cpu != nil || r.gpu != nil {
		t.Fatalf("cpu = %v, gpu = %v, want both nil", r.cpu, r.gpu)
	}
	if r.dimm != nil {
		t.Fatalf("dimm = %+v, want nil: an unreadable temperature is no reading", r.dimm)
	}
	if r.nvme == nil || *r.nvme != (TempMetrics{CurrentTemperature: 40}) {
		t.Fatalf("nvme = %+v, want 40 with no limit", r.nvme)
	}
	if got := readHwmon(filepath.Join(root, "missing")); got != (hwmonReadings{}) {
		t.Fatalf("missing root = %+v, want nothing", got)
	}
}

func TestSysMetricsCarriesTheDIMMOnlyWhileThereIsAReading(t *testing.T) {
	t.Parallel()

	without, err := json.Marshal(SysMetrics{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(without), `"dimm"`) || strings.Contains(string(without), `"nvme"`) {
		t.Fatalf("payload without readings = %s, want no dimm or nvme key", without)
	}

	with, err := json.Marshal(SysMetrics{DIMM: &TempMetrics{CurrentTemperature: 80.25, CriticalTemperature: 85}})
	if err != nil {
		t.Fatal(err)
	}
	// The exact keys feral-watchdog decodes.
	if !strings.Contains(string(with), `"dimm":{"current_temperature":80.25,"critical_temperature":85}`) {
		t.Fatalf("payload = %s, want the dimm object", with)
	}
}
