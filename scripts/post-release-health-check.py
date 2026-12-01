#!/usr/bin/env python3
"""Render and check the observations from a post-release device check."""

import json
import re
import sys


SLOTS = {"house-1": "House 1", "house-2": "House 2", "partner": "Partner"}
CHECKS = ("daily", "thumbnails", "cast")
RESULTS = ("pass", "fail", "blocked")
PLATFORMS = {"ios": "iOS", "android": "Android"}


def record(value, label):
    if not isinstance(value, dict):
        raise ValueError(f"{label} must be an object")
    return value


def field(data, key, label):
    value = data.get(key)
    if not isinstance(value, str) or not value.strip() or not value.isprintable():
        raise ValueError(f"{label}.{key} must be nonempty single-line text")
    return value.strip()


def build_identity(data, label):
    data = record(data, label)
    version = field(data, "version", label)
    build_hash = field(data, "hash", label).lower()
    if not re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", build_hash):
        raise ValueError(f"{label}.hash must be a full commit SHA or SHA-256 digest")
    return version, build_hash


def markdown(value):
    # Report text is supplied by operators. Keep it inside its heading or table cell.
    return re.sub(r"[&<>\[\]|`\\*_~!]", lambda match: f"&#{ord(match[0])};", value)


def render_report(data):
    data = record(data, "report")
    release = record(data.get("release"), "release")
    kind = release.get("kind")
    if kind not in ("app", "ffos"):
        raise ValueError("release.kind must be app or ffos")
    release_build = build_identity(release, "release")
    source = field(release, "record", "release")
    product = "App" if kind == "app" else "FFOS"
    store_builds = {}
    if kind == "app":
        expected = record(release.get("store_builds"), "release.store_builds")
        if not expected or not expected.keys() <= PLATFORMS.keys():
            raise ValueError("release.store_builds requires a build for ios, android, or both")
        store_builds = {p: field(expected, p, "release.store_builds") for p in expected}

    devices = record(data.get("devices"), "devices")
    if devices.keys() != SLOTS.keys():
        raise ValueError("devices must contain house-1, house-2, and partner")

    rows = []
    seen = set()
    covered_platforms = set()
    healthy = True
    for slot, title in SLOTS.items():
        device = record(devices[slot], slot)
        alias = field(device, "alias", slot)
        if alias.casefold() in seen:
            raise ValueError("each device must have a distinct FF1 alias")
        seen.add(alias.casefold())

        checks = record(device.get("checks"), f"{slot}.checks")
        if checks.keys() != set(CHECKS) or any(result not in RESULTS for result in checks.values()):
            raise ValueError(f"{slot}.checks requires daily, thumbnails, and cast with pass, fail, or blocked")
        checks_passed = all(result == "pass" for result in checks.values())
        notes = [field(device, "notes", slot)] if "notes" in device or not checks_passed else []

        builds = {}
        labels = {}
        app_platform = None
        app_store_matches = False
        for component in ("app", "ffos"):
            if component not in device:
                raise ValueError(f"{slot}.{component} needs build details or null if unverified")
            if device[component] is None:
                labels[component] = "Unverified"
                continue
            version, build_hash = builds[component] = build_identity(device[component], f"{slot}.{component}")
            if component == "app":
                app_platform = field(device[component], "platform", f"{slot}.app")
                if app_platform not in PLATFORMS:
                    raise ValueError(f"{slot}.app.platform must be ios or android")
                store_build = field(device[component], "store_build", f"{slot}.app")
                app_store_matches = store_build == store_builds.get(app_platform)
                version = f"{version} ({PLATFORMS[app_platform]} {store_build})"
            labels[component] = f"{version} · {build_hash}"

        release_matches = builds.get(kind) == release_build and (kind == "ffos" or app_store_matches)
        if kind == "app" and release_matches:
            covered_platforms.add(app_platform)
        builds_verified = len(builds) == 2
        if not release_matches:
            notes.append(f"Released {product} build unverified or mismatched")
        if not builds_verified:
            notes.append("Tested build identities incomplete")
        healthy = healthy and checks_passed and builds_verified and release_matches
        cells = [
            title, alias, labels["app"], labels["ffos"],
            *(checks[check] for check in CHECKS), " · ".join(notes),
        ]
        rows.append("| " + " | ".join(map(markdown, cells)) + " |")

    version, build_hash = release_build
    missing_platforms = [PLATFORMS[p] for p in store_builds if p not in covered_platforms]
    healthy = healthy and not missing_platforms
    outcome = "PASS" if healthy else "FAIL"
    released_build = f"Released build `{build_hash}`"
    if store_builds:
        released_build += " · " + ", ".join(f"{PLATFORMS[p]} {markdown(b)}" for p, b in store_builds.items())
    coverage_note = []
    if missing_platforms:
        platforms = ", ".join(missing_platforms)
        coverage_note = [f"Released store builds without a matching device row for {platforms}.", ""]
    return healthy, "\n".join([
        f"## {product} {markdown(version)} post-release health check",
        "",
        f"**{outcome}** · {released_build}",
        "",
        f"Build record at {markdown(source)}",
        "",
        *coverage_note,
        "| Slot | FF1 alias | App build | FFOS build | Daily | Thumbnails | Cast | Notes |",
        "| --- | --- | --- | --- | --- | --- | --- | --- |",
        *rows,
        "",
    ])


def main():
    try:
        healthy, summary = render_report(json.load(sys.stdin))
    except ValueError as error:
        # Validation errors use schema field names and never echo input values.
        print(f"Invalid post-release health check: {error}", file=sys.stderr)
        return 2
    print(summary)
    return 0 if healthy else 1


if __name__ == "__main__":
    sys.exit(main())
