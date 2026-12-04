#!/usr/bin/env python3
"""ff1-burnin-server.py: the loopback HTTP server of the factory test.

ff1-burnin.sh starts it (docs/plans/factory-test-menu.md §4.5). It serves the
test page's static tree, as `python3 -m http.server` did, and takes the two
things the page has to tell the script:

  POST /state {"screen": "<name>"}   the screen the page shows now. Written to
                                     RUN_DIR/screen as "<name> <uptime>", the
                                     uptime being whole seconds from the uptime
                                     file at the time of the report: the
                                     sampler compares it with its own read of
                                     the same file to know the report is
                                     fresh. Never the wall clock, which
                                     timesyncd may step on this boot.
  POST /run/hardware {"id": "<id>"}  run the unit checks. Written to
                                     RUN_DIR/hardware.request; the script's
                                     main loop picks it up and reports the id
                                     back in status.json when that run is done.

It binds a loopback address only: the factory boot may be on a network (a
remembered Wi-Fi on a fielded unit), and nothing here is for anyone but the
page on this unit. Both files are written whole, then renamed, so the script
never reads half of one.
"""

import argparse
import functools
import ipaddress
import json
import os
import re
import sys
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer

MAX_BODY = 1024  # bytes; both bodies are a few dozen
SCREEN_RE = re.compile(r"^[a-z0-9-]{1,32}$")
ID_RE = re.compile(r"^[a-z0-9]{1,32}$")


def write_whole(path, text):
    tmp = path + ".tmp"
    with open(tmp, "w", encoding="ascii") as f:
        f.write(text)
    os.replace(tmp, path)


def uptime_seconds(path):
    with open(path, encoding="ascii") as f:
        return int(float(f.read().split()[0]))


class Handler(SimpleHTTPRequestHandler):
    run_dir = ""
    uptime_file = ""

    def log_message(self, format, *args):  # noqa: A002 (the base class's name)
        pass  # a request every few seconds for days: nothing worth keeping

    def reply(self, code):
        self.send_response(code)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def body(self):
        """The request's JSON object, or None when it is not one."""
        try:
            length = int(self.headers.get("Content-Length", "0"))
        except ValueError:
            return None
        if length < 0 or length > MAX_BODY:
            return None
        try:
            data = json.loads(self.rfile.read(length) or b"{}")
        except ValueError:
            return None
        return data if isinstance(data, dict) else None

    def do_POST(self):  # noqa: N802 (the base class's name)
        data = self.body()
        if data is None:
            return self.reply(400)
        try:
            if self.path == "/state":
                screen = data.get("screen")
                if not isinstance(screen, str) or not SCREEN_RE.match(screen):
                    return self.reply(400)
                write_whole(
                    os.path.join(self.run_dir, "screen"),
                    f"{screen} {uptime_seconds(self.uptime_file)}\n",
                )
            elif self.path == "/run/hardware":
                run_id = data.get("id")
                if not isinstance(run_id, str) or not ID_RE.match(run_id):
                    return self.reply(400)
                write_whole(os.path.join(self.run_dir, "hardware.request"), run_id + "\n")
            else:
                return self.reply(404)
        except (OSError, ValueError, IndexError):
            return self.reply(500)
        return self.reply(204)


def main():
    p = argparse.ArgumentParser()
    p.add_argument("--port", type=int, required=True)
    p.add_argument("--bind", default="127.0.0.1")
    p.add_argument("--www", required=True, help="the static tree")
    p.add_argument("--run-dir", required=True, help="where screen and hardware.request go")
    p.add_argument("--uptime", default="/proc/uptime")
    a = p.parse_args()
    if not ipaddress.ip_address(a.bind).is_loopback:
        sys.exit(f"ff1-burnin-server: {a.bind} is not a loopback address")
    Handler.run_dir = a.run_dir
    Handler.uptime_file = a.uptime
    ThreadingHTTPServer((a.bind, a.port), functools.partial(Handler, directory=a.www)).serve_forever()


if __name__ == "__main__":
    main()
