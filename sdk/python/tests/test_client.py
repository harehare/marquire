import json
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer

from marquire import Marquire, MarquireError


class Fake(BaseHTTPRequestHandler):
    """A stand-in for the service that records what it is asked and answers from a script."""

    calls: list = []
    script: dict = {}

    def log_message(self, *a):
        pass

    def _serve(self):
        n = int(self.headers.get("Content-Length") or 0)
        body = json.loads(self.rfile.read(n)) if n else None
        Fake.calls.append((self.command, self.path, body, dict(self.headers)))
        answers = Fake.script.get((self.command, self.path), [(404, {"title": "Not Found", "detail": "unscripted"}, {})])
        status, payload, headers = answers.pop(0) if len(answers) > 1 else answers[0]
        raw = json.dumps(payload).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        for k, v in headers.items():
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(raw)

    do_GET = do_POST = do_PUT = do_DELETE = _serve


class ClientTest(unittest.TestCase):
    def setUp(self):
        Fake.calls, Fake.script = [], {}
        self.srv = HTTPServer(("127.0.0.1", 0), Fake)
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()
        self.addCleanup(self.srv.server_close)
        self.addCleanup(self.srv.shutdown)
        self.c = Marquire(f"http://127.0.0.1:{self.srv.server_port}", "tok", poll_interval=0.01)

    def test_a_branch_waits_for_its_operation_and_returns_the_database(self):
        Fake.script = {
            ("POST", "/v1/databases/src/branches"): [(202, {"id": "op1", "resource": "databases/new"}, {})],
            ("GET", "/v1/operations/op1"): [(200, {"id": "op1", "state": "running"}, {}), (200, {"id": "op1", "state": "succeeded"}, {})],
            ("GET", "/v1/databases/new"): [(200, {"id": "new", "name": "pr-1", "branch": {"database_id": "src"}}, {})],
        }
        db = self.c.branch("src", "pr-1", ttl_seconds=3600)
        self.assertEqual(db["branch"]["database_id"], "src")
        method, path, body, headers = Fake.calls[0]
        self.assertEqual(body, {"name": "pr-1", "ttl_seconds": 3600})
        self.assertEqual(headers["Authorization"], "Bearer tok")
        self.assertTrue(headers["Idempotency-Key"])

    def test_create_database_sends_the_idle_time(self):
        Fake.script = {
            ("POST", "/v1/databases"): [(202, {"id": "op1", "resource": "databases/d"}, {})],
            ("GET", "/v1/operations/op1"): [(200, {"id": "op1", "state": "succeeded"}, {})],
            ("GET", "/v1/databases/d"): [(200, {"id": "d"}, {})],
        }
        self.c.create_database("docs", idle_after_s=0)
        self.assertEqual(Fake.calls[0][2], {"name": "docs", "config": {"idle_after_s": 0}})

    def test_a_failed_operation_raises(self):
        Fake.script = {
            ("POST", "/v1/databases"): [(202, {"id": "op1", "resource": "databases/d"}, {})],
            ("GET", "/v1/operations/op1"): [(200, {"id": "op1", "state": "failed", "error": {"detail": "no room"}}, {})],
        }
        with self.assertRaises(MarquireError) as cm:
            self.c.create_database("docs")
        self.assertIn("no room", str(cm.exception))

    def test_wake_and_batch(self):
        Fake.script = {
            ("POST", "/v1/databases/d/wake"): [(202, {"state": "starting"}, {})],
            ("POST", "/v1/databases/d/sql/batch"): [(200, {"results": [{"status": 200, "body": {}}], "completed": 1}, {})],
        }
        self.assertEqual(self.c.wake("d"), "starting")
        out = self.c.sql_batch("d", ["SELECT 1"], continue_on_error=True)
        self.assertEqual(out["completed"], 1)
        self.assertEqual(Fake.calls[1][2], {"queries": ["SELECT 1"], "continue_on_error": True})

    def test_branch_from_a_point_in_time_sends_the_time(self):
        Fake.script = {
            ("POST", "/v1/databases/d/branches"): [(202, {"id": "op3", "state": "succeeded", "resource": "databases/b"}, {})],
            ("GET", "/v1/operations/op3"): [(200, {"id": "op3", "state": "succeeded", "resource": "databases/b"}, {})],
            ("GET", "/v1/databases/b"): [(200, {"id": "b"}, {})],
        }
        self.c.branch("d", "then", from_time="2026-01-02T03:04:05Z")
        self.assertEqual(Fake.calls[0][2], {"name": "then", "from_time": "2026-01-02T03:04:05Z"})

    def test_merge_and_reset_a_branch_wait_for_the_operation(self):
        Fake.script = {
            ("POST", "/v1/databases/b/merge"): [(202, {"id": "m1", "state": "pending"}, {})],
            ("GET", "/v1/operations/m1"): [(200, {"id": "m1", "state": "succeeded"}, {})],
            ("POST", "/v1/databases/b/reset"): [(202, {"id": "r1", "state": "pending"}, {})],
            ("GET", "/v1/operations/r1"): [(200, {"id": "r1", "state": "succeeded"}, {})],
        }
        self.c.merge_branch("b")
        self.c.reset_branch("b", to_fork=True)
        self.assertEqual(Fake.calls[2][2], {"to_fork": True})

    def test_insights_passes_the_options_and_returns_the_items(self):
        Fake.script = {("GET", "/v1/databases/d/insights?sort=count&limit=5"): [(200, {"items": [{"shape": "select ?", "queries": 3}]}, {})]}
        self.assertEqual(self.c.insights("d", sort="count", limit=5)[0]["queries"], 3)

    def test_wake_and_wait_reports_the_phase_until_running(self):
        Fake.script = {
            ("POST", "/v1/databases/d/wake"): [
                (202, {"state": "starting", "phase": "stopped", "retry_after_seconds": 0}, {}),
                (202, {"state": "starting", "phase": "starting", "retry_after_seconds": 0}, {}),
                (202, {"state": "running", "phase": "running"}, {}),
            ],
        }
        seen = []
        self.c.wake_and_wait("d", seen.append)
        self.assertEqual(seen, ["stopped", "starting", "running"])

    def test_detach_waits_for_the_operation(self):
        Fake.script = {
            ("POST", "/v1/databases/b/detach"): [(202, {"id": "op2", "state": "pending"}, {})],
            ("GET", "/v1/operations/op2"): [(200, {"id": "op2", "state": "succeeded"}, {})],
        }
        self.c.detach("b")
        self.assertEqual(Fake.calls[0][:2], ("POST", "/v1/databases/b/detach"))

    def test_compact_waits_for_the_operation(self):
        Fake.script = {
            ("POST", "/v1/databases/d/compact"): [(202, {"id": "op1", "state": "pending"}, {})],
            ("GET", "/v1/operations/op1"): [(200, {"id": "op1", "state": "succeeded"}, {})],
        }
        self.c.compact("d")
        self.assertEqual([c[:2] for c in Fake.calls], [("POST", "/v1/databases/d/compact"), ("GET", "/v1/operations/op1")])

    def test_a_starting_database_is_waited_for_on_the_data_path(self):
        Fake.script = {
            ("POST", "/v1/databases/d/sql"): [
                (503, {"title": "Service Unavailable", "type": "urn:marquire:problem:cold-start-timeout"}, {"Retry-After": "0"}),
                (200, {"rows": []}, {}),
            ],
        }
        self.assertEqual(self.c.sql("d", "SELECT 1"), {"rows": []})
        self.assertEqual(len(Fake.calls), 2)

    def test_problems_carry_their_code(self):
        Fake.script = {("POST", "/v1/databases/d/sql"): [(403, {"title": "Quota Exceeded", "detail": "full", "type": "urn:marquire:problem:quota-exceeded"}, {})]}
        with self.assertRaises(MarquireError) as cm:
            self.c.sql("d", "SELECT 1")
        self.assertEqual((cm.exception.status, cm.exception.code), (403, "quota-exceeded"))


if __name__ == "__main__":
    unittest.main()
