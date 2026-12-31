"""Forward alpha's encrypted connections without terminating TLS."""
import select
import socket
import socketserver
import sys
import threading


class Forward(socketserver.BaseRequestHandler):
    def handle(self):
        client = self.request
        with socket.socket() as upstream:
            if upstream.connect_ex(('127.0.0.1', 8377)):
                return
            relay = self.server
            sent = False
            while True:
                for src in select.select([client, upstream], [], [])[0]:
                    chunk = src.recv(65536)
                    if not chunk:
                        return
                    upload = src is client
                    if relay.mode == 'lose reply':
                        if upload:
                            sent = True
                        elif sent:
                            relay.mode = None
                            relay.hit.set()
                            return
                    (upstream if upload else client).sendall(chunk)
                    if relay.mode == ('upload' if upload else 'download'):
                        relay.remaining -= len(chunk)
                        if relay.remaining <= 0:
                            relay.mode = None
                            relay.hit.set()
                            relay.release.wait(12)


class Relay(socketserver.ThreadingTCPServer):
    mode = None

    def __init__(self):
        super().__init__(('127.0.0.1', 0), Forward)
        self.hit = threading.Event()
        self.release = threading.Event()
        threading.Thread(target=self.serve_forever, daemon=True).start()

    def arm(self, mode):
        self.hit.clear()
        self.release.clear()
        self.remaining = 6_000_000
        self.mode = mode

    def handle_error(self, request, client_address):
        # A killed peer can reset a socket with bytes still in flight.
        if not isinstance(sys.exc_info()[1], ConnectionError):
            raise
