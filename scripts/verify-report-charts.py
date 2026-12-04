#!/usr/bin/env python3
"""Count rendered charts per report section, via the Chrome DevTools Protocol.

Why not `--dump-dom`: in this environment Chrome does not exit after rendering (a
renderer child holds the pipe open), so DOM export hangs or comes back empty. CDP
asks the live page a question instead, which is reliable and also lets us assert
the thing that actually matters: every chart container owns a canvas.

Usage:
    python3 scripts/verify-report-charts.py <report.html|dir> [--browser PATH]

Exit codes: 0 every chart rendered, 1 some chart container stayed empty,
2 no browser, 3 bad arguments.
"""
import argparse
import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import time

import websocket  # websocket-client

BROWSERS = [
    r"C:\Program Files\Google\Chrome\Application\chrome.exe",
    r"C:\Program Files (x86)\Google\Chrome\Application\chrome.exe",
    r"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe",
    r"C:\Program Files\Microsoft\Edge\Application\msedge.exe",
    "/usr/bin/google-chrome", "/usr/bin/chromium", "/usr/bin/chromium-browser",
]

PROBE = """
(function () {
  var out = { total: document.querySelectorAll('.chart').length,
              canvas: document.querySelectorAll('canvas').length,
              sections: [] };
  document.querySelectorAll('section[id]').forEach(function (s) {
    // Only judge sections that are actually shown; a section hidden by a
    // category filter is supposed to have no canvas.
    if (s.offsetParent === null && getComputedStyle(s).display === 'none') return;
    var charts = s.querySelectorAll('.chart').length;
    if (!charts) return;
    out.sections.push({ id: s.id, charts: charts,
                        canvas: s.querySelectorAll('canvas').length });
  });
  return JSON.stringify(out);
})()
"""


def find_browser(explicit):
    if explicit:
        return explicit if os.path.exists(explicit) else ""
    for p in BROWSERS:
        if os.path.exists(p):
            return p
    for n in ("google-chrome", "chromium", "chromium-browser", "msedge"):
        w = shutil.which(n)
        if w:
            return w
    return ""


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


class Browser:
    def __init__(self, path):
        self.port = free_port()
        self.profile = tempfile.mkdtemp(prefix="verify-charts-")
        self.proc = subprocess.Popen(
            [path, "--headless=new", "--disable-gpu", "--no-sandbox",
             "--remote-debugging-port=%d" % self.port,
             "--user-data-dir=" + self.profile, "about:blank"],
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.ws_url = self._wait_ws()

    def _wait_ws(self):
        deadline = time.time() + 30
        while time.time() < deadline:
            try:
                import urllib.request
                with urllib.request.urlopen("http://127.0.0.1:%d/json/list" % self.port, timeout=2) as r:
                    for target in json.load(r):
                        if target.get("type") == "page":
                            return target["webSocketDebuggerUrl"]
            except Exception:
                pass
            time.sleep(0.5)
        raise RuntimeError("chrome did not expose a page target")

    def evaluate(self, url, expr, wait_s=25):
        ws = websocket.create_connection(self.ws_url, timeout=30)
        try:
            mid = [0]

            def call(method, params):
                mid[0] += 1
                ws.send(json.dumps({"id": mid[0], "method": method, "params": params}))
                while True:
                    msg = json.loads(ws.recv())
                    if msg.get("id") == mid[0]:
                        return msg

            call("Page.enable", {})
            call("Page.navigate", {"url": url})
            time.sleep(wait_s)          # let the batched renderer finish
            res = call("Runtime.evaluate", {"expression": expr, "returnByValue": True})
            return json.loads(res["result"]["result"]["value"])
        finally:
            ws.close()

    def close(self):
        try:
            self.proc.kill()
        except Exception:
            pass
        shutil.rmtree(self.profile, ignore_errors=True)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("target")
    ap.add_argument("--browser", default="")
    ap.add_argument("--wait", type=float, default=25)
    a = ap.parse_args()

    browser_path = find_browser(a.browser)
    if not browser_path:
        print("no Chrome/Chromium/Edge found; skipping (pass --browser)")
        return 2

    files = []
    if os.path.isdir(a.target):
        files = [os.path.join(a.target, n) for n in sorted(os.listdir(a.target))
                 if n.endswith(".html") and n != "index.html"]
    elif os.path.isfile(a.target):
        files = [a.target]
    if not files:
        print("no html to check under", a.target)
        return 3

    browser = Browser(browser_path)
    bad = 0
    try:
        for f in files:
            url = "file:///" + os.path.abspath(f).replace("\\", "/")
            try:
                r = browser.evaluate(url, PROBE, a.wait)
            except Exception as exc:
                print("  %-36s ERROR %s" % (os.path.basename(f), exc))
                bad += 1
                continue
            name = os.path.basename(f)
            for s in r["sections"]:
                flag = "ok" if s["canvas"] >= s["charts"] else "EMPTY"
                if flag != "ok":
                    bad += 1
                print("  %-36s %-14s charts=%-3d canvas=%-3d %s"
                      % (name, s["id"], s["charts"], s["canvas"], flag))
            print("  %-36s TOTAL charts=%d canvas=%d"
                  % (name, r["total"], r["canvas"]))
    finally:
        browser.close()
    return 0 if bad == 0 else 1


if __name__ == "__main__":
    sys.exit(main())
