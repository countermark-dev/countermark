"""Serves a snapshot's dist folder the way GitHub serves releases, for the
install script tests:

  /download/v<version>/<file>   the files in dist
  /latest                       a redirect to /tag/v<version>
  /bad/download/v<version>/...  the same files, with a wrong checksums.txt
  /short/download/v<version>/... the same files, with no checksum lines

python3 serve.py <dist> <version> <port>
"""
import http.server
import os
import sys

dist, version, port = sys.argv[1], sys.argv[2], int(sys.argv[3])


class Handler(http.server.BaseHTTPRequestHandler):
    def do_HEAD(self):
        self.handle_any(body=False)

    def do_GET(self):
        self.handle_any(body=True)

    def handle_any(self, body):
        path = self.path.split("?")[0]
        if path in ("/latest", "/bad/latest", "/short/latest"):
            self.send_response(302)
            self.send_header("Location", f"http://127.0.0.1:{port}/tag/v{version}")
            self.end_headers()
            return
        if path.startswith("/tag/"):
            # GitHub's release page: only its URL matters here.
            self.send_response(200)
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        bad = path.startswith("/bad/")
        short = path.startswith("/short/")
        if bad:
            path = path[4:]
        if short:
            path = path[6:]
        prefix = f"/download/v{version}/"
        name = path[len(prefix):] if path.startswith(prefix) else ""
        file = os.path.join(dist, name)
        if not name or "/" in name or not os.path.isfile(file):
            self.send_error(404)
            return
        with open(file, "rb") as f:
            data = f.read()
        if bad and name == "checksums.txt":
            # Every checksum wrong by one digit.
            data = b"".join((b"0" if l[:1] != b"0" else b"1") + l[1:] for l in data.splitlines(keepends=True))
        if short and name == "checksums.txt":
            # Only a line for a file that isn't in the release.
            data = b"0" * 64 + b"  countermark_other.tar.gz\n"
        self.send_response(200)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        if body:
            self.wfile.write(data)

    def log_message(self, *args):
        pass


http.server.ThreadingHTTPServer(("127.0.0.1", port), Handler).serve_forever()
