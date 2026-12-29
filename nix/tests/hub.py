"""Answers every request as MCPHub would a tool that worked."""

import http.server


class Hub(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.rfile.read(int(self.headers.get("Content-Length", 0)))
        self.send_response(200)
        self.end_headers()
        self.wfile.write(b"from hub")

    do_POST = do_GET


http.server.ThreadingHTTPServer(("127.0.0.1", 8000), Hub).serve_forever()
