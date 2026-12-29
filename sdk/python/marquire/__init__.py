"""Python client for the Marquire API.

It has no dependencies (only the standard library) and covers what a script or a notebook does with
a database: create and branch it, put documents in, query it.

    from marquire import Marquire

    c = Marquire("https://marquire.example.com", token)
    db = c.create_database("notes")           # waits until it is ready
    c.put_document(db["id"], "a.md", "# Hello")
    rows = c.sql(db["id"], "SELECT path FROM documents")

    preview = c.branch(db["id"], "pr-142", ttl_seconds=3 * 86400)   # a copy that deletes itself
    c.wake(db["id"])                                                 # start it before a burst of queries
    answers = c.sql_batch(db["id"], ["SELECT 1", "SELECT 2"])         # one request, several statements
"""

from __future__ import annotations

import ipaddress
import json
import secrets
import time
import urllib.error
import urllib.parse
import urllib.request
from typing import IO, Any, Iterable, Optional

__all__ = ["Marquire", "MarquireError"]


class MarquireError(Exception):
    """An RFC 9457 problem returned by the service."""

    def __init__(self, status: int, title: str, detail: str = "", retry_after: Optional[float] = None, code: str = ""):
        super().__init__(f"{title} (HTTP {status}): {detail}" if detail else f"{title} (HTTP {status})")
        self.status = status
        self.title = title
        self.detail = detail
        self.retry_after = retry_after
        # code is the problem type's last part, such as "quota-exceeded".
        self.code = code


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    """The service sends no redirect, and urllib would carry the token along to wherever one led."""

    def redirect_request(self, *args: Any, **kwargs: Any) -> None:
        return None


_opener = urllib.request.build_opener(_NoRedirect)


def _check_url(base_url: str) -> None:
    url = urllib.parse.urlsplit(base_url)
    host = url.hostname or ""
    if url.scheme != "http" or host == "localhost" or host.endswith(".localhost"):
        return
    try:
        if ipaddress.ip_address(host).is_loopback:
            return
    except ValueError:
        pass
    raise ValueError(f"refusing to send credentials unencrypted to {host}: use https, or pass allow_http=True")


def _read_only(on: bool) -> dict:
    return {"X-Marquire-Read-Only": "true"} if on else {}


class Marquire:
    def __init__(self, base_url: str, token: str = "", *, poll_interval: float = 0.5, timeout: float = 300.0, request_timeout: float = 60.0, allow_http: bool = False):
        if not allow_http:
            _check_url(base_url)
        self.base_url = base_url.rstrip("/")
        self.token = token
        self.poll_interval = poll_interval
        self.timeout = timeout
        self.request_timeout = request_timeout

    # ---- plumbing

    def _request(self, method: str, path: str, body: Any = None, headers: Optional[dict] = None) -> tuple[Any, dict]:
        h = {"Accept": "application/json"}
        if self.token:
            h["Authorization"] = "Bearer " + self.token
        data = None

        if isinstance(body, bytes):  # sent as it is; the caller says what it is
            data = body
        elif body is not None:
            data = json.dumps(body).encode()
            h["Content-Type"] = "application/json"
        h.update(headers or {})
        req = urllib.request.Request(self.base_url + path, data=data, method=method, headers=h)

        try:
            with _opener.open(req, timeout=self.request_timeout) as resp:
                raw = resp.read()
                out_headers = dict(resp.headers.items())
        except urllib.error.HTTPError as e:
            raise _problem(e) from None

        return (json.loads(raw) if raw else None), out_headers

    def _data(self, method: str, path: str, body: Any = None, headers: Optional[dict] = None) -> Any:
        """A request on the data path. A database that is starting answers 503, and a busy service 429, with a hint: wait and ask again.
        A 502 is not sent again: the request may have taken effect."""
        for attempt in range(6):
            try:
                return self._request(method, path, body, headers)[0]
            except MarquireError as e:
                if e.status not in (429, 503) or attempt == 5:
                    raise
                time.sleep(max(e.retry_after or 1, 1))

    # ---- databases

    def list_databases(self) -> list[dict]:
        out, token = [], ""
        while True:
            q = "?page_size=100" + (("&page_token=" + urllib.parse.quote(token)) if token else "")
            page = self._request("GET", "/v1/databases" + q)[0]
            out += page["items"]
            token = page.get("next_page_token") or ""
            if not token:
                return out

    def get_database(self, db_id: str) -> dict:
        return self._request("GET", f"/v1/databases/{db_id}")[0]

    def find_database(self, id_or_name: str) -> dict:
        """Accepts an ID or a name."""
        try:
            return self.get_database(id_or_name)
        except MarquireError as e:
            if e.status not in (400, 404):
                raise
        for d in self.list_databases():
            if d["name"] == id_or_name:
                return d
        raise MarquireError(404, "Not Found", f"no database {id_or_name}")

    def create_database(self, name: str, *, idle_after_s: Optional[int] = None, config: Optional[dict] = None) -> dict:
        """Creates a database and waits until it is active.

        idle_after_s is how many seconds without a query scale it to zero (30 and up); 0 keeps it
        running, which the plan limits.
        """
        cfg = dict(config or {})
        if idle_after_s is not None:
            cfg["idle_after_s"] = idle_after_s
        body: dict[str, Any] = {"name": name}
        if cfg:
            body["config"] = cfg
        return self._finish(self._request("POST", "/v1/databases", body, {"Idempotency-Key": _key()})[0])

    def update_database(self, db_id: str, *, name: Optional[str] = None, config: Optional[dict] = None) -> dict:
        """Renames a database and/or changes its settings, waits, and returns it. A setting left out stays
        as it is. Changing protected needs db:admin."""
        body: dict[str, Any] = {}
        if name is not None:
            body["name"] = name
        if config:
            body["config"] = config
        if not body:
            raise ValueError("give a name or a config")
        _, headers = self._request("GET", f"/v1/databases/{db_id}")
        etag = next((v for k, v in headers.items() if k.lower() == "etag"), "")
        op = self._request("PATCH", f"/v1/databases/{db_id}", body, {"If-Match": etag, "Idempotency-Key": _key()})[0]
        self.wait(op["id"])
        return self.get_database(db_id)

    def protect_database(self, db_id: str) -> dict:
        """Refuses every write made directly to a database (documents, imports, SQL that changes anything) and
        its deletion, for every token. It changes by merging a branch into it (merge_branch). Needs db:admin."""
        return self.update_database(db_id, config={"protected": True})

    def unprotect_database(self, db_id: str) -> dict:
        """Allows writes to a protected database again. Needs db:admin."""
        return self.update_database(db_id, config={"protected": False})

    def delete_database(self, db_id: str, *, purge: bool = False) -> None:
        """Deletes a database. Unless purge is set, a service that keeps deleted databases for a while
        lets undelete_database bring it back."""
        _, headers = self._request("GET", f"/v1/databases/{db_id}")
        etag = next((v for k, v in headers.items() if k.lower() == "etag"), "")
        query = "?purge=true" if purge else ""
        op = self._request("DELETE", f"/v1/databases/{db_id}{query}", None, {"If-Match": etag, "Idempotency-Key": _key()})[0]
        self.wait(op["id"])

    def list_deleted_databases(self) -> list[dict]:
        out, token = [], ""
        while True:
            q = "?deleted=true&page_size=100" + (("&page_token=" + urllib.parse.quote(token)) if token else "")
            page = self._request("GET", "/v1/databases" + q)[0]
            out += page["items"]
            token = page.get("next_page_token") or ""
            if not token:
                return out

    def undelete_database(self, db_id: str, name: Optional[str] = None) -> dict:
        return self._request("POST", f"/v1/databases/{db_id}/undelete", {"name": name} if name else {})[0]

    def purge_database(self, db_id: str) -> None:
        op = self._request("POST", f"/v1/databases/{db_id}/purge", None, {"Idempotency-Key": _key()})[0]
        self.wait(op["id"])

    def branch(self, db_id: str, name: str, *, ttl_seconds: Optional[int] = None) -> dict:
        """Copies a database into a new one that is deleted after ttl_seconds (default 7 days, at most
        30), and waits for it. The source is not changed."""
        body: dict[str, Any] = {"name": name}
        if ttl_seconds:
            body["ttl_seconds"] = ttl_seconds
        return self._finish(self._request("POST", f"/v1/databases/{db_id}/branches", body, {"Idempotency-Key": _key()})[0])

    def restore(self, db_id: str, backup_id: str, new_name: str) -> dict:
        """Creates a new database from a backup and waits for it. The source is not changed."""
        body = {"backup_id": backup_id, "name": new_name}
        return self._finish(self._request("POST", f"/v1/databases/{db_id}/restore", body, {"Idempotency-Key": _key()})[0])

    def compact(self, db_id: str) -> None:
        """Reclaims the dead space in a database's store and waits. The database is stopped meanwhile
        (queries get 503 with Retry-After) and starts again with the next query. It takes a new
        backup, which counts against the database's backups. Needs db:admin."""
        self.wait(self._request("POST", f"/v1/databases/{db_id}/compact", None, {"Idempotency-Key": _key()})[0]["id"])

    def detach(self, db_id: str) -> None:
        """Makes a branch that shares its source's pages a database of its own, and waits. The branch is
        stopped meanwhile (queries get 503 with Retry-After) and no longer expires. Needs db:admin."""
        self.wait(self._request("POST", f"/v1/databases/{db_id}/detach", None, {"Idempotency-Key": _key()})[0]["id"])

    def merge_branch(self, db_id: str) -> None:
        """Publishes a branch made at once (one that shares its source's pages) on the database it was cut
        from, by document path, and waits. Both are stopped meanwhile. A document changed differently on both
        sides is a conflict: this raises, the message lists the paths, and nothing is merged. The branch keeps
        its changes; reset_branch takes it back to the source. Needs db:write on both."""
        self.wait(self._request("POST", f"/v1/databases/{db_id}/merge", None, {"Idempotency-Key": _key()})[0]["id"])

    def revert_merge(self, db_id: str) -> None:
        """Undoes a branch's newest merge on the database it was cut from, and waits. Both are stopped
        meanwhile. Raises if there is none to undo, or a document it changed has changed since."""
        self.wait(self._request("POST", f"/v1/databases/{db_id}/revert-merge", None, {"Idempotency-Key": _key()})[0]["id"])

    def reset_branch(self, db_id: str, *, to_fork: bool = False) -> None:
        """Throws a branch's changes away and waits: back to its source as it is now, or with to_fork to where
        it was cut. The branch is stopped meanwhile."""
        self.wait(self._request("POST", f"/v1/databases/{db_id}/reset", {"to_fork": to_fork}, {"Idempotency-Key": _key()})[0]["id"])

    def wake(self, db_id: str) -> str:
        """Starts a database that is scaled to zero, so the next query does not wait. Returns "running" or "starting"."""
        return self._request("POST", f"/v1/databases/{db_id}/wake")[0]["state"]

    def insights(self, db_id: str, *, from_day: str = "", to_day: str = "", sort: str = "", limit: int = 0) -> list:
        """What a database was asked, grouped by the shape of the statement (literals replaced by ?).
        sort is total_time, count, max_time, errors or bytes_out. Days are UTC, YYYY-MM-DD. It does not wake the database."""
        q = {k: v for k, v in (("from", from_day), ("to", to_day), ("sort", sort), ("limit", limit or "")) if v != ""}
        path = f"/v1/databases/{db_id}/insights" + (("?" + urllib.parse.urlencode(q)) if q else "")
        return self._request("GET", path)[0]["items"]

    def searches(self, db_id: str, *, from_day: str = "", to_day: str = "", empty: bool = False, limit: int = 0) -> dict:
        """What was searched for, the most frequent first: {"enabled", "items": [{"query", "searches", "empty"}], ...}.
        empty leaves only what found nothing. enabled is False unless the database keeps its searches
        (config search_log). Days are UTC, YYYY-MM-DD. It does not wake the database."""
        q = {k: v for k, v in (("from", from_day), ("to", to_day), ("empty", "true" if empty else ""), ("limit", limit or "")) if v != ""}
        return self._request("GET", f"/v1/databases/{db_id}/searches" + (("?" + urllib.parse.urlencode(q)) if q else ""))[0]

    def metrics(self, db_id: str, range: str = "24h") -> dict:
        """How much memory and CPU a database used, and how big its store was, over the last "1h", "24h" or "7d".
        Points are absent for spans when it was stopped; memory_bytes and cpu_cores are absent where the host cannot measure them. It does not wake the database."""
        return self._request("GET", f"/v1/databases/{db_id}/metrics?range={urllib.parse.quote(range)}")[0]

    def wake_and_wait(self, db_id: str, on_progress=None) -> None:
        """Starts a database and returns when it serves queries. on_progress(phase) is called each time it is asked."""
        deadline = time.monotonic() + self.timeout
        while True:
            out = self._request("POST", f"/v1/databases/{db_id}/wake")[0]
            if on_progress:
                on_progress(out.get("phase", ""))
            if out["state"] == "running":
                return
            if time.monotonic() > deadline:
                raise MarquireError(504, "timed out waiting for the database to start", db_id)
            time.sleep(max(out.get("retry_after_seconds", 1), 1))

    def wait(self, operation_id: str) -> dict:
        """Polls an operation until it succeeds. Raises if it fails, is cancelled or takes too long."""
        deadline = time.monotonic() + self.timeout
        while True:
            op = self._request("GET", f"/v1/operations/{operation_id}")[0]
            if op["state"] == "succeeded":
                return op
            if op["state"] in ("failed", "cancelled"):
                raise MarquireError(409, f"operation {op['state']}", json.dumps(op.get("error") or {}))
            if time.monotonic() > deadline:
                raise MarquireError(504, "timed out waiting for the operation", operation_id)
            time.sleep(self.poll_interval)

    def list_operations(self, db_id: str = "", *, limit: int = 50) -> list[dict]:
        """The latest operations, newest first; with db_id only that database's. At most 200."""
        q = {"page_size": max(1, min(int(limit), 200)), **({"target": f"databases/{db_id}"} if db_id else {})}
        return self._request("GET", "/v1/operations?" + urllib.parse.urlencode(q))[0]["items"]

    def cancel_operation(self, operation_id: str) -> None:
        self._request("POST", f"/v1/operations/{operation_id}/cancel")

    def rotate_key(self, db_id: str, *, revoke_previous: bool = False) -> None:
        """Starts replacing a database's internal key, without downtime. revoke_previous ends the old one at
        once, for one that has leaked."""
        self._request("POST", f"/v1/databases/{db_id}/rotate-key", {"revoke_previous": revoke_previous})

    # ---- reviews

    def list_reviews(self) -> list[dict]:
        """The reviews that are open."""
        return self._request("GET", "/v1/reviews")[0]["items"]

    def get_review(self, branch_id: str) -> dict:
        return self._request("GET", f"/v1/databases/{branch_id}/review")[0]

    def request_review(self, branch_id: str, title: str) -> dict:
        """Asks for a branch to be reviewed. While the review is open, SQL on the branch only reads."""
        return self._request("POST", f"/v1/databases/{branch_id}/review", {"title": title})[0]

    def approve_review(self, branch_id: str, revision: int) -> dict:
        """Approves the branch as it was at revision. Only a signed-in person who did not ask for the review can."""
        return self._request("POST", f"/v1/databases/{branch_id}/review/approve", {"revision": revision})[0]

    def close_review(self, branch_id: str) -> None:
        self._request("DELETE", f"/v1/databases/{branch_id}/review")

    def _finish(self, op: dict) -> dict:
        self.wait(op["id"])
        return self.get_database((op.get("resource") or "").removeprefix("databases/"))

    # ---- data

    def sql(self, db_id: str, query: str, params: Optional[Iterable[Any]] = None, *, read_only: bool = False) -> Any:
        """Runs a query. $1, $2, ... in it stand for params, so values need no quoting (mq-db 0.5 or later).
        With read_only the database refuses a statement that would change anything, whatever the token may do."""
        body: dict[str, Any] = {"query": query}
        if params is not None:
            body["params"] = list(params)
        return self._data("POST", f"/v1/databases/{db_id}/sql", body, _read_only(read_only))

    def saved_queries(self, db_id: str) -> list[dict]:
        """The caller's saved queries for a database, and those shared with them:
        [{"id", "name", "query", "visibility", "mine", "author", ...}]."""
        return self._request("GET", f"/v1/databases/{db_id}/queries")[0]["items"]

    def save_query(self, db_id: str, name: str, query: str, *, visibility: str = "private") -> dict:
        """Saves a query under a name the caller has not used in this database. visibility "organization"
        shares it with everyone who can read the database."""
        return self._request("POST", f"/v1/databases/{db_id}/queries", {"name": name, "query": query, "visibility": visibility})[0]

    def update_saved_query(self, db_id: str, query_id: str, *, name: str = "", query: str = "", visibility: str = "") -> dict:
        """Changes a saved query of the caller's own. What is left out stays as it is."""
        body = {k: v for k, v in (("name", name), ("query", query), ("visibility", visibility)) if v}
        return self._request("PATCH", f"/v1/databases/{db_id}/queries/{query_id}", body)[0]

    def delete_saved_query(self, db_id: str, query_id: str) -> None:
        """Deletes a saved query: the caller's own or, for an administrator, a shared one."""
        self._request("DELETE", f"/v1/databases/{db_id}/queries/{query_id}")

    def list_checks(self, db_id: str) -> list[dict]:
        """The checks of a database (queries whose answer should be empty) and what each found last."""
        return self._request("GET", f"/v1/databases/{db_id}/checks")[0]["items"]

    def run_checks(self, db_id: str) -> list[dict]:
        """Runs them now. On a branch it answers for the branch, and keeps nothing."""
        return self._request("POST", f"/v1/databases/{db_id}/checks/run")[0]["items"]

    def set_check(self, db_id: str, check_id: str, every: str = "day") -> dict:
        """Adds a check (broken-links, unlinked, no-heading, no-tags, or the ID of a shared saved query),
        or changes how often it runs: day, week or manual."""
        return self._request("PUT", f"/v1/databases/{db_id}/checks/{check_id}", {"every": every})[0]

    def delete_check(self, db_id: str, check_id: str) -> None:
        self._request("DELETE", f"/v1/databases/{db_id}/checks/{check_id}")

    def find_saved_query(self, db_id: str, id_or_name: str) -> dict:
        """The saved query with that ID or name. The caller's own goes before a shared one; several
        shared by one name are an error."""
        found = self.saved_queries(db_id)
        for q in found:
            if q["id"] == id_or_name or (q["mine"] and q["name"] == id_or_name):
                return q
        shared = [q for q in found if q["name"] == id_or_name]
        if len(shared) > 1:
            raise MarquireError(409, "Conflict", f"{len(shared)} members share a query named {id_or_name}: use its ID")
        if not shared:
            raise MarquireError(404, "Not Found", f"no saved query {id_or_name}")
        return shared[0]

    def run_saved_query(self, db_id: str, id_or_name: str, params: Optional[Iterable[Any]] = None, *, read_only: bool = False) -> Any:
        """Runs the saved query with that ID or name, as it is now. A shared one is its author's to
        change: run it with read_only, or read it with find_saved_query first, if that matters."""
        return self.sql(db_id, self.find_saved_query(db_id, id_or_name)["query"], params, read_only=read_only)

    def transaction(self, db_id: str, statements: Iterable[Any]) -> Any:
        """Runs up to 50 statements that take effect together or not at all. Each is SQL text or
        {"query", "params"} and counts as a query for the monthly allowance (mq-db 0.5 or later)."""
        return self._data("POST", f"/v1/databases/{db_id}/sql/transaction", {"statements": list(statements)})

    def sql_batch(self, db_id: str, queries: Iterable[str], *, continue_on_error: bool = False, read_only: bool = False) -> dict:
        """Runs up to 50 statements in one request, in order. It is not a transaction: statements
        that worked before a failure stay done. A failed one ends the batch unless continue_on_error.
        Each statement counts as a query for the monthly allowance.

        Returns {"results": [{"status", "body"}], "completed": n, "stopped": "error"|"quota"|absent}.
        """
        body: dict[str, Any] = {"queries": list(queries)}
        if continue_on_error:
            body["continue_on_error"] = True
        return self._data("POST", f"/v1/databases/{db_id}/sql/batch", body, _read_only(read_only))

    def put_document(self, db_id: str, path: str, content: str) -> None:
        self._data("PUT", f"/v1/databases/{db_id}/documents", {"path": path, "content": content})

    def delete_document(self, db_id: str, path: str) -> None:
        self._data("DELETE", f"/v1/databases/{db_id}/documents?path={urllib.parse.quote(path)}")

    # ---- reading documents

    def list_documents(self, db_id: str, prefix: str = "", *, after: str = "", limit: int = 100) -> list[dict]:
        """Documents whose path starts with prefix, ordered by path: {"path", "title", "tags"}. At most
        1000 at once; pass the last path as after for the next ones."""
        like = prefix.replace("\\", "\\\\").replace("%", "\\%").replace("_", "\\_") + "%"
        q = f"SELECT path, title, tags FROM documents WHERE path LIKE {_quote(like)} ESCAPE '\\'"
        if after:
            q += f" AND path > {_quote(after)}"
        return self.sql(db_id, q + f" ORDER BY path LIMIT {_clamp(limit)}")

    def read_document(self, db_id: str, path: str) -> Optional[str]:
        """A document as Markdown, or None if there is none with that path. It is rebuilt from the blocks the
        database keeps, so not byte for byte; emphasis and links need an mq-db newer than 0.5.1."""
        try:
            return self._data("GET", f"/v1/databases/{db_id}/documents/content?path={urllib.parse.quote(path, safe='')}")["content"]
        except MarquireError as e:
            if e.code == "document-not-found":
                return None
            raise

    def document_versions(self, db_id: str, path: str) -> list[dict]:
        """The versions kept of a document, newest first: {"version", "time", "kind", "size"}. kind is "write",
        "restore", "delete", or "found" for what it was when its first change was recorded. Versions are kept
        while config document_history is on."""
        return self._data("GET", f"/v1/databases/{db_id}/documents/history?" + urllib.parse.urlencode({"path": path}))["items"]

    def read_document_version(self, db_id: str, path: str, version: str) -> Optional[str]:
        """The Markdown a document had, as it was sent, or None if that version is not kept."""
        try:
            return self._data("GET", f"/v1/databases/{db_id}/documents/content?" + urllib.parse.urlencode({"path": path, "version": version}))["content"]
        except MarquireError as e:
            if e.code == "document-not-found":
                return None
            raise

    def deleted_documents(self, db_id: str) -> list[dict]:
        """The deleted documents that can be restored, the last one first: {"path", "delete_time"}."""
        return self._data("GET", f"/v1/databases/{db_id}/documents/deleted")["items"]

    def restore_document(self, db_id: str, path: str, version: str = "") -> None:
        """Puts a version back, as a write that can be undone the same way. A deleted document needs no
        version: it comes back as it last was."""
        self._data("POST", f"/v1/databases/{db_id}/documents/restore", {"path": path, **({"version": version} if version else {})})

    def search(self, db_id: str, query: str, *, limit: int = 20) -> list[dict]:
        """Blocks that match a full-text query, best match first: {"path", "section", "block_type",
        "content"}. section is where in the document the block is: the slugs of the headings above it,
        such as "deploy/rollback", or empty above the first heading. A block that holds the query as it
        is written matches too, which finds the words inside a run of Japanese or Chinese. At most 1000."""
        return self._data("POST", f"/v1/databases/{db_id}/search", {"query": query, "limit": _clamp(limit)})["items"]

    def search_all(self, query: str, *, limit: int = 5, wake: bool = False, database_ids: Optional[list[str]] = None) -> dict:
        """Searches every database the token can use except branches, or those in database_ids:
        {"databases": [{"database_id", "name", "items", "semantic"}], "skipped": [{"database_id", "name", "reason"}],
        "failed": [{"database_id", "name", "status", "detail"}]}. Matches are listed by database, at most limit (up
        to 50) from each. A database that is not running is in skipped unless wake is set. Each database searched
        counts as a query."""
        body: dict = {"query": query, "limit": min(_clamp(limit), 50), "wake": wake}
        if database_ids is not None:
            body["database_ids"] = database_ids
        return self._data("POST", "/v1/search", body)

    def import_archive(self, db_id: str, archive: bytes, *, prefix: str = "", strip: int = 0) -> dict:
        """Puts the Markdown files of a .zip or .tar.gz into the database. The answer says how many
        were imported, skipped and failed; "truncated" means the archive was over the service's limit."""
        query = urllib.parse.urlencode({k: v for k, v in (("prefix", prefix), ("strip", strip)) if v})
        path = f"/v1/databases/{db_id}/import" + ("?" + query if query else "")
        return self._request("POST", path, archive, {"Content-Type": "application/gzip"})[0]

    # ---- backups

    def list_backups(self, db_id: str) -> list[dict]:
        """The latest 100 backups of a database."""
        return self._request("GET", f"/v1/databases/{db_id}/backups?page_size=100")[0]["items"]

    def create_backup(self, db_id: str) -> None:
        """Takes a backup and waits for it."""
        self.wait(self._request("POST", f"/v1/databases/{db_id}/backups", None, {"Idempotency-Key": _key()})[0]["id"])

    def get_backup_policy(self, db_id: str) -> dict:
        """{"enabled", "interval_seconds", "retain"}. A database without a policy has it disabled."""
        return self._request("GET", f"/v1/databases/{db_id}/backup-policy")[0]

    def set_backup_policy(self, db_id: str, *, enabled: bool = True, interval_seconds: int = 86400, retain: int = 7) -> None:
        """Takes a backup every interval_seconds and keeps the newest retain of them."""
        self._request("PUT", f"/v1/databases/{db_id}/backup-policy", {"enabled": enabled, "interval_seconds": interval_seconds, "retain": retain})

    def delete_backup(self, backup_id: str) -> None:
        self._request("DELETE", f"/v1/backups/{backup_id}")

    def download_backup(self, backup_id: str, out: IO[bytes]) -> int:
        """Asks for a copy of the backup, waits for it and writes it to out: a gzipped tar that
        mq-db restore reads. Returns the bytes written."""
        export = self._request("POST", f"/v1/backups/{backup_id}/export")[0]
        deadline = time.monotonic() + self.timeout
        while export["state"] == "pending":
            if time.monotonic() > deadline:
                raise MarquireError(504, "timed out waiting for the export", backup_id)
            time.sleep(self.poll_interval)
            export = self._request("GET", f"/v1/backups/{backup_id}/export")[0]
        if export["state"] == "failed":
            raise MarquireError(409, "export failed", export.get("message") or "")

        req = urllib.request.Request(f"{self.base_url}/v1/backups/{backup_id}/download",
                                     headers={"Authorization": "Bearer " + self.token})
        written = 0
        try:
            with _opener.open(req, timeout=self.request_timeout) as resp:
                while chunk := resp.read(1 << 20):
                    written += out.write(chunk)
        except urllib.error.HTTPError as e:
            raise _problem(e) from None
        return written

    # ---- tokens

    def list_tokens(self) -> list[dict]:
        return self._request("GET", "/v1/tokens?page_size=100")[0]["items"]

    def create_token(self, name: str, scopes: Iterable[str], *, expires_in_days: int = 0,
                     database_ids: Optional[Iterable[str]] = None, allowed_cidrs: Optional[Iterable[str]] = None) -> dict:
        """Returns {"token": ..., "secret": ...}. The secret is shown only here."""
        body: dict[str, Any] = {"name": name, "scopes": list(scopes)}
        if expires_in_days:
            body["expires_in_days"] = expires_in_days
        if database_ids:
            body["database_ids"] = list(database_ids)
        if allowed_cidrs:
            body["allowed_cidrs"] = list(allowed_cidrs)
        return self._request("POST", "/v1/tokens", body)[0]

    def revoke_token(self, token_id: str) -> None:
        self._request("DELETE", f"/v1/tokens/{token_id}")

    def rotate_token(self, token_id: str) -> dict:
        """Replaces one of the caller's tokens with one that may do the same and lasts as long. The old one
        stops working at once. Returns {"token": ..., "secret": ...}."""
        return self._request("POST", f"/v1/tokens/{token_id}/rotate")[0]

    def list_org_tokens(self, org_id: str) -> list[dict]:
        """The API tokens of every member: {"token", "user_id", "email"}. Needs org:admin."""
        out, token = [], ""
        while True:
            q = "?page_size=100" + (("&page_token=" + urllib.parse.quote(token)) if token else "")
            page = self._request("GET", f"/v1/orgs/{org_id}/tokens{q}")[0]
            out += page["items"]
            token = page.get("next_page_token") or ""
            if not token:
                return out

    def revoke_org_token(self, org_id: str, token_id: str) -> None:
        """Revokes a member's API token. Needs org:admin; an owner's token takes an owner."""
        self._request("DELETE", f"/v1/orgs/{org_id}/tokens/{token_id}")

    def list_ci_trusts(self) -> list[dict]:
        """The caller's GitHub Actions trusts; all the organization's for an org:admin."""
        return self._request("GET", "/v1/ci-trusts")[0]["items"]

    def create_ci_trust(self, repository: str, scopes: Iterable[str], database_ids: Iterable[str], *, ref: str = "", environment: str = "") -> dict:
        """Lets workflows of a repository (owner/name) sign in without a stored secret."""
        body: dict[str, Any] = {"repository": repository, "scopes": list(scopes), "database_ids": list(database_ids)}
        body.update({k: v for k, v in (("ref", ref), ("environment", environment)) if v})
        return self._request("POST", "/v1/ci-trusts", body)[0]

    def delete_ci_trust(self, trust_id: str) -> None:
        """Removes a trust and revokes the tokens issued under it."""
        self._request("DELETE", f"/v1/ci-trusts/{trust_id}")

    def exchange_github_token(self, trust_id: str, id_token: str) -> str:
        """Trades a workflow's identity token for an access token of the trust, which lasts an hour, and uses it from now on."""
        self.token = self._request("POST", "/v1/auth/github-actions", {"trust_id": trust_id, "id_token": id_token})[0]["secret"]
        return self.token

    # ---- account

    def login(self, email: str, password: str, *, mfa_code: str = "", org_id: str = "") -> dict:
        """Signs in, and uses the session from now on."""
        body = {"email": email, "password": password}
        body.update({k: v for k, v in (("mfa_code", mfa_code), ("org_id", org_id)) if v})
        out = self._request("POST", "/v1/login", body)[0]
        self.token = out["token"]["secret"]
        return out

    def me(self) -> dict:
        return self._request("GET", "/v1/me")[0]

    def status(self) -> dict:
        """The public service status. Needs no token."""
        return self._request("GET", "/v1/status")[0]

    def list_sessions(self) -> list[dict]:
        return self._request("GET", "/v1/sessions")[0]["items"]

    def revoke_session(self, session_id: str) -> None:
        self._request("DELETE", f"/v1/sessions/{session_id}")

    def revoke_other_sessions(self) -> int:
        """Signs out every session but this one, and returns how many. API tokens stay."""
        return self._request("POST", "/v1/sessions/revoke-others")[0]["revoked"]

    # ---- organizations

    def audit_log(self, org_id: str, *, action: str = "", limit: int = 50) -> list[dict]:
        """The newest audit events, newest first (needs org:admin). action keeps those whose action starts
        with it ("token."). At most 1000."""
        want, out, token = _clamp(limit), [], ""
        while len(out) < want:
            q = {k: v for k, v in (("page_size", min(want - len(out), 100)), ("action", action), ("page_token", token)) if v}
            page = self._request("GET", f"/v1/orgs/{org_id}/audit-log?" + urllib.parse.urlencode(q))[0]
            out += page["items"]
            token = page.get("next_page_token") or ""
            if not token:
                break
        return out

    def rename_org(self, org_id: str, name: str) -> dict:
        return self._request("PATCH", f"/v1/orgs/{org_id}", {"name": name})[0]

    def set_member_role(self, org_id: str, user_id: str, role: str) -> dict:
        return self._request("PATCH", f"/v1/orgs/{org_id}/members/{user_id}", {"role": role})[0]

    def set_member_access(self, org_id: str, access: str) -> None:
        """What members may do with databases they have no access of their own to: none, read or write."""
        self._request("PUT", f"/v1/orgs/{org_id}/member-access", {"access": access})

    def list_database_access(self, database_id: str) -> list[dict]:
        """What each member may do with a database. Needs org:admin."""
        return self._request("GET", f"/v1/databases/{database_id}/access")[0]["items"]

    def set_database_access(self, database_id: str, user_id: str, access: str) -> dict:
        """Gives a member an access of their own: none, read or write."""
        return self._request("PUT", f"/v1/databases/{database_id}/access/{user_id}", {"access": access})[0]

    def reset_database_access(self, database_id: str, user_id: str) -> None:
        """Takes it back, which leaves them the organization's default."""
        self._request("DELETE", f"/v1/databases/{database_id}/access/{user_id}")

    def get_ip_allowlist(self, org_id: str) -> dict:
        """{"cidrs", "your_ip"}. Needs org:admin."""
        return self._request("GET", f"/v1/orgs/{org_id}/ip-allowlist")[0]

    def set_ip_allowlist(self, org_id: str, cidrs: Iterable[str]) -> dict:
        """Replaces the allowlist; none allows any address. It must include the caller's own."""
        return self._request("PUT", f"/v1/orgs/{org_id}/ip-allowlist", {"cidrs": list(cidrs)})[0]

    def get_maintenance_window(self, org_id: str) -> Optional[dict]:
        """When scheduled work may run, or None: at any time."""
        try:
            return self._request("GET", f"/v1/orgs/{org_id}/maintenance-window")[0]
        except MarquireError as e:
            if e.status == 404:
                return None
            raise

    def set_maintenance_window(self, org_id: str, days: Iterable[str], start: str, duration_minutes: int, *, auto_compact: bool = False) -> None:
        """days are "sun" to "sat", and start is HH:MM."""
        body = {"days": list(days), "start": start, "duration_minutes": duration_minutes, "auto_compact": auto_compact}
        self._request("PUT", f"/v1/orgs/{org_id}/maintenance-window", body)

    def delete_maintenance_window(self, org_id: str) -> None:
        self._request("DELETE", f"/v1/orgs/{org_id}/maintenance-window")

    def list_orgs(self) -> list[dict]:
        return self._request("GET", "/v1/orgs?page_size=100")[0]["items"]

    def create_org(self, name: str) -> dict:
        return self._request("POST", "/v1/orgs", {"name": name})[0]

    def list_members(self, org_id: str) -> list[dict]:
        return self._request("GET", f"/v1/orgs/{org_id}/members?page_size=100")[0]["items"]

    def remove_member(self, org_id: str, user_id: str) -> None:
        self._request("DELETE", f"/v1/orgs/{org_id}/members/{user_id}")

    def invite(self, org_id: str, email: str, role: str = "member") -> dict:
        """Mails an invitation. role is "member", "admin" or "owner"."""
        return self._request("POST", f"/v1/orgs/{org_id}/invitations", {"email": email, "role": role})[0]

    def list_invitations(self, org_id: str) -> list[dict]:
        return self._request("GET", f"/v1/orgs/{org_id}/invitations?page_size=100")[0]["items"]

    def revoke_invitation(self, org_id: str, invitation_id: str) -> None:
        self._request("DELETE", f"/v1/orgs/{org_id}/invitations/{invitation_id}")

    # ---- webhooks

    def list_webhooks(self, org_id: str) -> list[dict]:
        return self._request("GET", f"/v1/orgs/{org_id}/webhooks")[0]["items"]

    def create_webhook(self, org_id: str, url: str, events: Iterable[str] = ("*",), description: str = "") -> dict:
        """Returns {"webhook": ..., "secret": ...}. The signing secret is shown only here."""
        body = {"url": url, "events": list(events), "description": description}
        return self._request("POST", f"/v1/orgs/{org_id}/webhooks", body)[0]

    def set_webhook_enabled(self, org_id: str, webhook_id: str, enabled: bool) -> dict:
        return self._request("PATCH", f"/v1/orgs/{org_id}/webhooks/{webhook_id}", {"enabled": enabled})[0]

    def delete_webhook(self, org_id: str, webhook_id: str) -> None:
        self._request("DELETE", f"/v1/orgs/{org_id}/webhooks/{webhook_id}")

    def webhook_deliveries(self, org_id: str, webhook_id: str) -> list[dict]:
        """The newest 100 deliveries to a webhook."""
        return self._request("GET", f"/v1/orgs/{org_id}/webhooks/{webhook_id}/deliveries?page_size=100")[0]["items"]

    def test_webhook(self, org_id: str, webhook_id: str) -> dict:
        """Queues a webhook.test event; webhook_deliveries has the result."""
        return self._request("POST", f"/v1/orgs/{org_id}/webhooks/{webhook_id}/test")[0]

    def usage(self, month: str = "") -> dict:
        """Monthly usage: queries, data, running seconds and cold starts. month is "YYYY-MM"."""
        return self._request("GET", "/v1/usage" + (f"?month={urllib.parse.quote(month)}" if month else ""))[0]

    def get_org_sso(self, org_id: str) -> dict:
        """The organization's own sign-in provider (OpenID Connect). The client secret is never returned."""
        return self._data("GET", f"/v1/orgs/{org_id}/sso")

    def set_org_sso(self, org_id: str, issuer: str, client_id: str, client_secret: Optional[str] = None) -> dict:
        """Connects the provider; the service checks the issuer's discovery document first.

        Leave client_secret out to keep the stored one (the issuer must not change). Needs an admin.
        """
        body = {"issuer": issuer, "client_id": client_id}
        if client_secret:
            body["client_secret"] = client_secret
        return self._data("PUT", f"/v1/orgs/{org_id}/sso", body)

    def delete_org_sso(self, org_id: str) -> None:
        """Removes the provider: everyone is unlinked from it and it stops being required."""
        self._data("DELETE", f"/v1/orgs/{org_id}/sso")

    def require_sso(self, org_id: str, required: bool = True) -> None:
        """Members and admins must sign in with the provider; owners are exempt, API tokens unaffected.

        The caller must have linked the provider themselves in the browser first.
        """
        self._data("PUT", f"/v1/orgs/{org_id}/sso/requirement", {"required": required})

    def unlink_sso(self, org_id: str) -> None:
        """Unlinks the caller's account from the organization's provider."""
        self._data("DELETE", f"/v1/sso/{org_id}/link")


def _quote(s: str) -> str:
    return "'" + s.replace("'", "''") + "'"


def _clamp(limit: int) -> int:
    return max(1, min(int(limit), 1000))


def _key() -> str:
    return secrets.token_hex(12)


def _problem(e: urllib.error.HTTPError) -> MarquireError:
    try:
        p = json.loads(e.read() or b"{}")
    except ValueError:
        p = {}
    finally:
        e.close()  # the error holds the connection open
    retry = e.headers.get("Retry-After") if e.headers else None
    return MarquireError(
        e.code,
        p.get("title") or e.reason or "error",
        p.get("detail") or p.get("error") or "",  # error: the database's own answer to SQL it cannot run
        float(retry) if retry and retry.replace(".", "", 1).isdigit() else None,
        (p.get("type") or "").rsplit(":", 1)[-1],
    )
