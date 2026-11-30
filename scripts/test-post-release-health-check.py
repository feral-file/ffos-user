#!/usr/bin/env python3

import json
from pathlib import Path
import subprocess
import sys
import unittest


ROOT = Path(__file__).resolve().parent.parent
EXAMPLE = ROOT / "docs/examples/post-release-health-check.json"


class ReportTest(unittest.TestCase):
    def setUp(self):
        self.report = json.loads(EXAMPLE.read_text())
        self.devices = self.report["devices"]
        for device in self.devices.values():
            device["checks"] = dict.fromkeys(device["checks"], "pass")

    def run_report(self):
        return subprocess.run(
            [sys.executable, ROOT / "scripts/post-release-health-check.py"],
            input=json.dumps(self.report), capture_output=True, text=True,
        )

    def test_app_and_ffos_releases_pass(self):
        for kind, product in [("app", "App"), ("ffos", "FFOS")]:
            with self.subTest(kind=kind):
                build = self.devices["house-1"][kind]
                self.report["release"].update(version=build["version"], hash=build["hash"], kind=kind)
                result = self.run_report()
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn(f"## {product} ", result.stdout)
                self.assertIn("**PASS**", result.stdout)
                self.assertEqual(result.stdout.count("| pass "), 9)
                for device in self.devices.values():
                    self.assertIn(device["alias"], result.stdout)
                    self.assertIn(device["app"]["hash"], result.stdout)
                    self.assertIn(device["ffos"]["hash"], result.stdout)

    def test_failures_and_blockers_keep_the_full_matrix(self):
        self.devices["house-1"]["checks"]["daily"] = "fail"
        self.devices["house-1"]["notes"] = "Daily shows yesterday's work | retry failed"
        self.devices["partner"]["app"] = None
        self.devices["partner"]["checks"]["cast"] = "blocked"
        self.devices["partner"]["notes"] = "Store rollout pending"
        result = self.run_report()
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("**FAIL**", result.stdout)
        self.assertIn("| fail | pass | pass |", result.stdout)
        self.assertIn("| pass | pass | blocked |", result.stdout)
        self.assertIn("Daily shows yesterday's work &#124; retry failed", result.stdout)
        self.assertIn("Store rollout pending", result.stdout)
        self.assertIn("| House 2 |", result.stdout)

    def test_passes_on_wrong_build_do_not_certify_release(self):
        for key, value in [("version", "1.2.2"), ("hash", "a" * 40), ("store_build", "455")]:
            with self.subTest(key=key):
                app = self.devices["partner"]["app"]
                original = app[key]
                app[key] = value
                result = self.run_report()
                app[key] = original
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn("Released App build unverified or mismatched", result.stdout)

    def test_requires_a_device_for_each_released_app_platform(self):
        self.devices["house-2"]["app"].update(platform="ios", store_build="456")
        result = self.run_report()
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("without a matching device row for Android", result.stdout)

        del self.report["release"]["store_builds"]["android"]
        result = self.run_report()
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_unverified_companion_build_does_not_certify_release(self):
        self.devices["partner"]["ffos"] = None
        result = self.run_report()
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("Tested build identities incomplete", result.stdout)

    def test_requires_three_distinct_device_slots(self):
        self.devices["partner"]["alias"] = "HOUSE-EAST"
        result = self.run_report()
        self.assertEqual(result.returncode, 2)
        self.assertIn("distinct FF1 alias", result.stderr)

        del self.devices["partner"]
        result = self.run_report()
        self.assertEqual(result.returncode, 2)
        self.assertIn("devices must contain", result.stderr)

    def test_rejects_invalid_hash_and_missing_check(self):
        self.devices["house-1"]["ffos"]["hash"] = "abc123"
        result = self.run_report()
        self.assertEqual(result.returncode, 2)
        self.assertIn("house-1.ffos.hash", result.stderr)
        self.assertEqual(result.stdout, "")

        del self.devices["house-1"]["checks"]["thumbnails"]
        result = self.run_report()
        self.assertEqual(result.returncode, 2)
        self.assertIn("house-1.checks", result.stderr)

    def test_example_requires_recording_real_observations(self):
        self.report = json.loads(EXAMPLE.read_text())
        result = self.run_report()
        self.assertEqual(result.returncode, 2)
        self.assertIn("house-1.checks", result.stderr)
        self.assertEqual(result.stdout, "")


if __name__ == "__main__":
    unittest.main()
