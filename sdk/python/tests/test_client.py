import io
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

    do_GET = do_POST = do_PUT = do_PATCH = do_DELETE = _serve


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

    def test_sql_can_be_made_to_only_read(self):
        Fake.script = {
            ("POST", "/v1/databases/d/sql"): [(200, [], {})],
            ("POST", "/v1/databases/d/sql/batch"): [(200, {"results": [], "completed": 0}, {})],
        }
        for on in (True, False):
            self.c.sql("d", "SELECT 1", read_only=on)
            self.c.sql_batch("d", ["SELECT 1"], read_only=on)
        sent = [{k.lower(): v for k, v in c[3].items()}.get("x-marquire-read-only") for c in Fake.calls]
        self.assertEqual(sent, ["true", "true", None, None])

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

    def test_metrics_asks_for_the_range(self):
        Fake.script = {("GET", "/v1/databases/d/metrics?range=7d"): [(200, {"range": "7d", "step_seconds": 3060, "points": [{"store_bytes": 5}]}, {})]}
        self.assertEqual(self.c.metrics("d", "7d")["points"][0]["store_bytes"], 5)

    def test_insights_passes_the_options_and_returns_the_items(self):
        Fake.script = {("GET", "/v1/databases/d/insights?sort=count&limit=5"): [(200, {"items": [{"shape": "select ?", "queries": 3}]}, {})]}
        self.assertEqual(self.c.insights("d", sort="count", limit=5)[0]["queries"], 3)

    def test_searches_passes_the_options(self):
        Fake.script = {("GET", "/v1/databases/d/searches?empty=true&limit=5"): [(200, {"enabled": True, "items": [{"query": "vpn", "searches": 3, "empty": 3}]}, {})]}
        self.assertEqual(self.c.searches("d", empty=True, limit=5)["items"][0]["query"], "vpn")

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

    def test_a_statement_that_may_have_run_is_not_sent_again(self):
        Fake.script = {("POST", "/v1/databases/d/sql"): [(502, {"title": "Bad Gateway", "type": "urn:marquire:problem:upstream-unavailable"}, {})]}
        with self.assertRaises(MarquireError) as cm:
            self.c.sql("d", "INSERT INTO t VALUES (1)")
        self.assertEqual((cm.exception.status, len(Fake.calls)), (502, 1))

    def test_a_document_is_read_and_a_missing_one_is_none(self):
        url = "/v1/databases/d/documents/content?path=a%2Fb.md"
        problem = {"title": "Not Found", "type": "urn:marquire:problem:"}
        Fake.script = {("GET", url): [(200, {"path": "a/b.md", "content": "# B"}, {}), (404, {**problem, "type": problem["type"] + "document-not-found"}, {}),
                                      (404, {**problem, "type": problem["type"] + "not-found"}, {})]}
        self.assertEqual(self.c.read_document("d", "a/b.md"), "# B")
        self.assertIsNone(self.c.read_document("d", "a/b.md"))
        with self.assertRaises(MarquireError):  # the database is not there
            self.c.read_document("d", "a/b.md")

    def test_the_tokens_of_an_organization_are_read_page_by_page(self):
        Fake.script = {
            ("GET", "/v1/orgs/o/tokens?page_size=100"): [(200, {"items": [{"email": "a"}], "next_page_token": "n"}, {})],
            ("GET", "/v1/orgs/o/tokens?page_size=100&page_token=n"): [(200, {"items": [{"email": "b"}]}, {})],
        }
        self.assertEqual([t["email"] for t in self.c.list_org_tokens("o")], ["a", "b"])

    def test_the_calls_send_what_the_api_takes(self):
        ok = [(200, {"secret": "s2", "token": {"secret": "s3"}, "items": [], "revoked": 2}, {})]
        c = self.c
        for call, method, path, body in (
            (lambda: c.rotate_token("t"), "POST", "/v1/tokens/t/rotate", None),
            (lambda: c.revoke_org_token("o", "t"), "DELETE", "/v1/orgs/o/tokens/t", None),
            (lambda: c.request_review("b", "Look"), "POST", "/v1/databases/b/review", {"title": "Look"}),
            (lambda: c.approve_review("b", 3), "POST", "/v1/databases/b/review/approve", {"revision": 3}),
            (lambda: c.set_backup_policy("d", retain=3), "PUT", "/v1/databases/d/backup-policy", {"enabled": True, "interval_seconds": 86400, "retain": 3}),
            (lambda: c.create_ci_trust("a/b", ["db:read"], ["d"], ref="r"), "POST", "/v1/ci-trusts", {"repository": "a/b", "scopes": ["db:read"], "database_ids": ["d"], "ref": "r"}),
            (lambda: c.set_member_access("o", "read"), "PUT", "/v1/orgs/o/member-access", {"access": "read"}),
            (lambda: c.set_database_access("d", "u", "none"), "PUT", "/v1/databases/d/access/u", {"access": "none"}),
            (lambda: c.reset_database_access("d", "u"), "DELETE", "/v1/databases/d/access/u", None),
            (lambda: c.set_check("d", "no-tags", "week"), "PUT", "/v1/databases/d/checks/no-tags", {"every": "week"}),
            (lambda: c.delete_check("d", "no-tags"), "DELETE", "/v1/databases/d/checks/no-tags", None),
            (lambda: c.set_ip_allowlist("o", ["::1"]), "PUT", "/v1/orgs/o/ip-allowlist", {"cidrs": ["::1"]}),
            (lambda: c.audit_log("o", action="token."), "GET", "/v1/orgs/o/audit-log?page_size=50&action=token.", None),
            (lambda: c.list_operations("d"), "GET", "/v1/operations?page_size=50&target=databases%2Fd", None),
            (lambda: c.rotate_key("d"), "POST", "/v1/databases/d/rotate-key", {"revoke_previous": False}),
            (lambda: c.login("a", "p", mfa_code="1"), "POST", "/v1/login", {"email": "a", "password": "p", "mfa_code": "1"}),
        ):
            Fake.calls, Fake.script = [], {(method, path): ok}
            call()
            self.assertEqual(Fake.calls[0][:3], (method, path, body))
        self.assertEqual(c.token, "s3")  # login uses the session from now on

    def test_problems_carry_their_code(self):
        Fake.script = {("POST", "/v1/databases/d/sql"): [(403, {"title": "Quota Exceeded", "detail": "full", "type": "urn:marquire:problem:quota-exceeded"}, {})]}
        with self.assertRaises(MarquireError) as cm:
            self.c.sql("d", "SELECT 1")
        self.assertEqual((cm.exception.status, cm.exception.code), (403, "quota-exceeded"))

    def test_saved_queries_are_found_and_run(self):
        q = lambda i, name, mine: {"id": i, "name": name, "query": "SELECT " + i, "mine": mine}
        Fake.script = {
            ("GET", "/v1/databases/d/queries"): [(200, {"items": [q("1", "a", False), q("2", "a", True), q("3", "b", False), q("4", "b", False), q("5", "c", False)]}, {})],
            ("POST", "/v1/databases/d/sql"): [(200, [], {})],
        }
        self.assertEqual([self.c.find_saved_query("d", x)["id"] for x in ("a", "1", "4", "c")], ["2", "1", "4", "5"])
        for name, status in (("b", 409), ("nope", 404)):
            with self.assertRaises(MarquireError) as cm:
                self.c.run_saved_query("d", name)
            self.assertEqual(cm.exception.status, status)
        self.c.run_saved_query("d", "c", [1])
        self.assertEqual(Fake.calls[-1][2], {"query": "SELECT 5", "params": [1]})

    def test_saved_queries_are_made_and_changed(self):
        Fake.script = {
            ("POST", "/v1/databases/d/queries"): [(201, {"id": "1"}, {})],
            ("PATCH", "/v1/databases/d/queries/1"): [(200, {"id": "1"}, {})],
        }
        self.c.save_query("d", "a", "SELECT 1")
        self.c.update_saved_query("d", "1", visibility="organization")
        self.assertEqual([c[2] for c in Fake.calls], [{"name": "a", "query": "SELECT 1", "visibility": "private"}, {"visibility": "organization"}])

    def test_the_reason_the_database_gives_is_kept(self):
        Fake.script = {("POST", "/v1/databases/d/sql"): [(400, {"error": "unknown column: nope"}, {})]}
        with self.assertRaises(MarquireError) as cm:
            self.c.sql("d", "SELECT nope FROM documents")
        self.assertIn("unknown column: nope", str(cm.exception))

    def _updating(self, final):
        Fake.script = {
            ("GET", "/v1/databases/d"): [(200, final, {"ETag": '"v3"'})],
            ("PATCH", "/v1/databases/d"): [(202, {"id": "op1"}, {})],
            ("GET", "/v1/operations/op1"): [(200, {"id": "op1", "state": "running"}, {}), (200, {"id": "op1", "state": "succeeded"}, {})],
        }

    def test_protect_sends_the_setting_with_the_etag_and_waits(self):
        self._updating({"id": "d", "name": "prod", "config": {"protected": True}})
        db = self.c.protect_database("d")
        self.assertTrue(db["config"]["protected"])
        patch = next(c for c in Fake.calls if c[0] == "PATCH")
        self.assertEqual(patch[2], {"config": {"protected": True}})
        self.assertEqual(patch[3]["If-Match"], '"v3"')
        self.assertTrue(patch[3]["Idempotency-Key"])
        self.assertEqual(Fake.calls[-1][1], "/v1/databases/d")  # and it is read again once done

    def test_unprotect_sends_false_not_nothing(self):
        self._updating({"id": "d", "name": "prod", "config": {"protected": False}})
        self.c.unprotect_database("d")
        self.assertEqual(next(c for c in Fake.calls if c[0] == "PATCH")[2], {"config": {"protected": False}})

    def test_update_database_sends_only_what_it_is_given(self):
        self._updating({"id": "d", "name": "renamed"})
        self.c.update_database("d", name="renamed")
        self.assertEqual(next(c for c in Fake.calls if c[0] == "PATCH")[2], {"name": "renamed"})
        with self.assertRaises(ValueError):
            self.c.update_database("d")

    def test_a_token_that_may_not_change_protection_gets_the_problem(self):
        Fake.script = {
            ("GET", "/v1/databases/d"): [(200, {"id": "d"}, {"ETag": '"v1"'})],
            ("PATCH", "/v1/databases/d"): [(403, {"title": "Forbidden", "detail": "token lacks scope db:admin", "type": "urn:marquire:problem:forbidden"}, {})],
        }
        with self.assertRaises(MarquireError) as cm:
            self.c.protect_database("d")
        self.assertEqual((cm.exception.status, cm.exception.code), (403, "forbidden"))

    def test_a_protected_database_is_not_deleted(self):
        Fake.script = {
            ("GET", "/v1/databases/d"): [(200, {"id": "d"}, {"ETag": '"v1"'})],
            ("DELETE", "/v1/databases/d"): [(409, {"title": "Conflict", "detail": "the database is protected", "type": "urn:marquire:problem:conflict"}, {})],
        }
        with self.assertRaises(MarquireError) as cm:
            self.c.delete_database("d")
        self.assertEqual(cm.exception.status, 409)
        self.assertIn("protected", str(cm.exception))

    def test_a_database_can_be_created_protected(self):
        Fake.script = {
            ("POST", "/v1/databases"): [(202, {"id": "op1", "resource": "databases/d"}, {})],
            ("GET", "/v1/operations/op1"): [(200, {"id": "op1", "state": "succeeded"}, {})],
            ("GET", "/v1/databases/d"): [(200, {"id": "d"}, {})],
        }
        self.c.create_database("prod", config={"protected": True}, idle_after_s=600)
        self.assertEqual(Fake.calls[0][2], {"name": "prod", "config": {"protected": True, "idle_after_s": 600}})

    def test_merge_and_reset_send_the_right_requests(self):
        Fake.script = {
            ("POST", "/v1/databases/b/merge"): [(202, {"id": "m"}, {})],
            ("POST", "/v1/databases/b/reset"): [(202, {"id": "r"}, {})],
            ("GET", "/v1/operations/m"): [(200, {"id": "m", "state": "failed", "error": {"detail": "merge conflict: a.md"}}, {})],
            ("GET", "/v1/operations/r"): [(200, {"id": "r", "state": "succeeded"}, {})],
        }
        with self.assertRaises(Exception) as cm:
            self.c.merge_branch("b")
        self.assertIn("a.md", str(cm.exception))
        self.c.reset_branch("b")
        self.c.reset_branch("b", to_fork=True)
        resets = [c[2] for c in Fake.calls if c[1] == "/v1/databases/b/reset"]
        self.assertEqual(resets, [{"to_fork": False}, {"to_fork": True}])

    def test_single_sign_on_requests(self):
        Fake.script = {
            ("GET", "/v1/orgs/o1/sso"): [(200, {"configured": False, "required": False, "callback_url": ""}, {})],
            ("PUT", "/v1/orgs/o1/sso"): [(200, {"configured": True, "issuer": "https://idp.example.com"}, {})],
            ("PUT", "/v1/orgs/o1/sso/requirement"): [(200, {"required": True}, {})],
            ("DELETE", "/v1/sso/o1/link"): [(204, {}, {})],
            ("DELETE", "/v1/orgs/o1/sso"): [(204, {}, {})],
        }
        self.assertFalse(self.c.get_org_sso("o1")["configured"])
        self.c.set_org_sso("o1", "https://idp.example.com", "marquire", "s3cret")
        self.c.set_org_sso("o1", "https://idp.example.com", "marquire")  # keeps the stored secret
        self.c.require_sso("o1")
        self.c.require_sso("o1", False)
        self.c.unlink_sso("o1")
        self.c.delete_org_sso("o1")
        bodies = [c[2] for c in Fake.calls if c[0] == "PUT"]
        self.assertEqual(bodies, [
            {"issuer": "https://idp.example.com", "client_id": "marquire", "client_secret": "s3cret"},
            {"issuer": "https://idp.example.com", "client_id": "marquire"},
            {"required": True},
            {"required": False},
        ])

    def test_reading_documents_quotes_what_it_is_given(self):
        Fake.script = {("POST", "/v1/databases/d/sql"): [(200, [], {})]}
        self.c.list_documents("d", "a_'%", after="b'", limit=5000)
        listing = Fake.calls[0][2]["query"]
        self.assertIn("LIKE 'a\\_''\\%%' ESCAPE '\\' AND path > 'b''' ORDER BY path LIMIT 1000", listing)

    def test_search_leaves_the_query_to_the_service(self):
        hit = {"path": "a.md", "section": "a", "block_type": "paragraph", "content": "it's 5%"}
        Fake.script = {("POST", "/v1/databases/d/search"): [(200, {"items": [hit]}, {})]}
        self.assertEqual(self.c.search("d", "it's 5%", limit=5000), [hit])
        self.assertEqual(Fake.calls[0][2], {"query": "it's 5%", "limit": 1000})

    def test_document_history(self):
        docs = "/v1/databases/d/documents"
        version = {"version": "v1", "time": "2026-01-01T00:00:00Z", "kind": "write", "size": 3}
        missing = {"type": "urn:marquire:problem:document-not-found", "status": 404, "title": "Not Found"}
        Fake.script = {
            ("GET", docs + "/history?path=a%2Fb.md"): [(200, {"path": "a/b.md", "items": [version]}, {})],
            ("GET", docs + "/content?path=a%2Fb.md&version=v1"): [(200, {"path": "a/b.md", "content": "# B"}, {}), (404, missing, {})],
            ("GET", docs + "/deleted"): [(200, {"items": [{"path": "x.md", "delete_time": "2026-01-01T00:00:00Z"}]}, {})],
            ("POST", docs + "/restore"): [(200, {"path": "a/b.md"}, {}), (200, {"path": "x.md"}, {})],
        }
        self.assertEqual(self.c.document_versions("d", "a/b.md"), [version])
        self.assertEqual(self.c.read_document_version("d", "a/b.md", "v1"), "# B")
        self.assertIsNone(self.c.read_document_version("d", "a/b.md", "v1"))
        self.assertEqual(self.c.deleted_documents("d")[0]["path"], "x.md")
        self.c.restore_document("d", "a/b.md", "v1")
        self.c.restore_document("d", "x.md")
        self.assertEqual([c[2] for c in Fake.calls if c[0] == "POST"], [{"path": "a/b.md", "version": "v1"}, {"path": "x.md"}])

    def test_search_all(self):
        answer = {"databases": [], "skipped": [{"database_id": "d", "name": "docs", "reason": "not_running"}], "failed": []}
        Fake.script = {("POST", "/v1/search"): [(200, answer, {}), (200, answer, {})]}
        self.assertEqual(self.c.search_all("vpn"), answer)
        self.c.search_all("vpn", limit=500, wake=True, database_ids=["d"])
        self.assertEqual([c[2] for c in Fake.calls], [
            {"query": "vpn", "limit": 5, "wake": False},
            {"query": "vpn", "limit": 50, "wake": True, "database_ids": ["d"]}])

    def test_tokens_and_backups(self):
        Fake.script = {
            ("POST", "/v1/tokens"): [(201, {"token": {"id": "t"}, "secret": "s"}, {})],
            ("POST", "/v1/backups/b/export"): [(202, {"state": "pending"}, {})],
            ("GET", "/v1/backups/b/export"): [(200, {"state": "ready"}, {})],
            ("GET", "/v1/backups/b/download"): [(200, {"archive": 1}, {})],
        }
        self.assertEqual(self.c.create_token("ci", ["db:read"], allowed_cidrs=["10.0.0.0/8"])["secret"], "s")
        self.assertEqual(Fake.calls[0][2], {"name": "ci", "scopes": ["db:read"], "allowed_cidrs": ["10.0.0.0/8"]})
        out = io.BytesIO()
        self.assertEqual(self.c.download_backup("b", out), len(out.getvalue()))
        self.assertEqual(json.loads(out.getvalue()), {"archive": 1})


class URLTest(unittest.TestCase):
    def test_credentials_need_tls_off_this_host(self):
        for url in ("https://marquire.example", "http://localhost:8080", "http://127.0.0.2", "http://[::1]:1"):
            Marquire(url, "t")
        for url in ("http://marquire.example", "http://10.0.0.1", "HTTP://localhost.example"):
            with self.assertRaises(ValueError):
                Marquire(url, "t")
        Marquire("http://marquire.example", "t", allow_http=True)


if __name__ == "__main__":
    unittest.main()
