# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Izusoft Technologies and the Countermark contributors
#
# Sets up the KQL live test on a Kusto database you own (a free Azure Data
# Explorer cluster, or an Eventhouse's KQL database). This script WRITES to
# that database: it runs the control commands in setup.kql and loads the
# rows. Countermark itself never does this; it only reads.
#
#   CLUSTER=https://<query URI> DATABASE=<database> python load-adx.py load sales.csv.gz
#   CLUSTER=... DATABASE=... python load-adx.py history   # send history.kql
#   CLUSTER=... DATABASE=... python load-adx.py counts    # row counts only
#   CLUSTER=... DATABASE=... python load-adx.py drop      # drop what load made
#
# load runs setup.kql block 1 (SalesRaw), streams the CSV into SalesRaw with
# .ingest inline in batches of BATCH_ROWS rows (20000 by default, about
# 2 MB a call), checks the row count, then runs blocks 3 to 7. Block 6, the
# materialized view, may be refused: the README says to go on without it,
# so that one is a warning. Everything else that fails stops the script
# with exit code 1.
#
# Sign-in: the Azure CLI's (az login first). The token is fetched with
# az account get-access-token, kept in memory and never printed or written.
# Needs only the Python standard library.
import csv
import gzip
import io
import json
import os
import re
import shutil
import subprocess
import sys
import time
import urllib.error
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
RESOURCE = "https://kusto.kusto.windows.net"
APP = "countermark-live-test-setup"
COLUMNS = ["Invoice", "StockCode", "Description", "Quantity", "InvoiceDate", "Price", "CustomerId", "Country"]


def fail(msg):
    print(msg, file=sys.stderr)
    sys.exit(1)


class Kusto:
    def __init__(self, cluster, database):
        self.cluster = cluster.rstrip("/")
        self.database = database
        self._token = None
        self._at = 0.0

    def token(self):
        # A fresh token every 40 minutes; az gives ones that last an hour or more.
        if self._token is None or time.time() - self._at > 40 * 60:
            az = shutil.which("az")
            if not az:
                fail("The Azure CLI (az) isn't on PATH. Install it and run az login.")
            r = subprocess.run([az, "account", "get-access-token", "--resource", RESOURCE, "--query", "accessToken", "-o", "tsv"],
                               capture_output=True, text=True)
            if r.returncode != 0 or not r.stdout.strip():
                fail("az account get-access-token failed. Run az login (with --allow-no-subscriptions for a personal "
                     "account with no Azure subscription), then try again.\n" + r.stderr.strip())
            self._token = r.stdout.strip()
            self._at = time.time()
        return self._token

    def post(self, path, csl, readonly=False, app=APP, tries=4):
        options = {"request_app_name": app, "servertimeout": "00:30:00"}
        if readonly:
            options["request_readonly"] = True
        body = json.dumps({"db": self.database, "csl": csl, "properties": {"Options": options}}).encode("utf-8")
        wait = 5
        for attempt in range(1, tries + 1):
            req = urllib.request.Request(self.cluster + path, data=body, method="POST", headers={
                "Authorization": "Bearer " + self.token(),
                "Content-Type": "application/json; charset=utf-8",
                "Accept": "application/json",
                "x-ms-app": app,
            })
            try:
                with urllib.request.urlopen(req, timeout=1800) as res:
                    return json.loads(res.read().decode("utf-8"))
            except urllib.error.HTTPError as e:
                detail = e.read().decode("utf-8", "replace")[:600]
                if e.code in (429, 500, 502, 503, 504) and attempt < tries:
                    print(f"    HTTP {e.code}, trying again in {wait} s", file=sys.stderr)
                    time.sleep(wait)
                    wait *= 3
                    continue
                raise RuntimeError(f"HTTP {e.code}: {detail}") from None
            except urllib.error.URLError as e:
                if attempt < tries:
                    print(f"    {e.reason}, trying again in {wait} s", file=sys.stderr)
                    time.sleep(wait)
                    wait *= 3
                    continue
                raise RuntimeError(str(e.reason)) from None
        raise RuntimeError("no answer")

    def mgmt(self, csl):
        return self.post("/v1/rest/mgmt", csl)

    def scalar(self, query):
        """The first value of the first row of a read-only query."""
        out = self.post("/v1/rest/query", query, readonly=True)
        rows = out["Tables"][0]["Rows"]
        return rows[0][0] if rows else None


def blocks():
    """setup.kql as {block number: commands}, comment lines left out."""
    out, n = {}, None
    with open(os.path.join(HERE, "setup.kql"), encoding="utf-8") as f:
        for line in f:
            m = re.match(r"^// (\d+)\. ", line)
            if m:
                n = int(m.group(1))
                out[n] = []
                continue
            if n is None or line.lstrip().startswith("//"):
                continue
            out[n].append(line.rstrip("\n"))
    return {k: "\n".join(v).strip() for k, v in out.items()}


def run_block(k, n, text):
    print(f"setup.kql block {n}...")
    try:
        k.mgmt(text)
    except RuntimeError as e:
        fail(f"setup.kql block {n} failed: {e}")


def batches(path, size):
    """The CSV's rows, header left out, as CSV text of up to size rows."""
    opener = gzip.open if path.endswith(".gz") else open
    with opener(path, "rt", newline="", encoding="utf-8") as f:
        r = csv.reader(f)
        header = next(r)
        if header != COLUMNS:
            fail(f"{path} has columns {header}, not {COLUMNS}: make it with prepare.py")
        buf, w, n = io.StringIO(), None, 0
        w = csv.writer(buf, lineterminator="\n")
        for row in r:
            if len(row) != len(COLUMNS):
                fail(f"{path}: a row with {len(row)} columns: {row[:3]}")
            w.writerow(row)
            n += 1
            if n == size:
                yield n, buf.getvalue()
                buf = io.StringIO()
                w = csv.writer(buf, lineterminator="\n")
                n = 0
        if n:
            yield n, buf.getvalue()


def counts(k):
    for t in ("SalesRaw", "Sales", "Customers", "LoadedDaily"):
        try:
            print(f"{t}: {k.scalar(t + ' | count')} rows")
        except RuntimeError as e:
            if t == "LoadedDaily":
                print("LoadedDaily: not there (the materialized view was refused or not made)")
            else:
                fail(f"{t} | count failed: {e}")


def load(k, path):
    b = blocks()
    run_block(k, 1, b[1])
    have = k.scalar("SalesRaw | count")
    if have:
        fail(f"SalesRaw already has {have} rows. Drop what an earlier run made first: "
             "bash testdata/kql/delete-sample.sh --drop")
    size = int(os.environ.get("BATCH_ROWS", "20000"))
    sent = nbytes = calls = 0
    started = time.time()
    print(f"Loading {path} into SalesRaw, {size} rows a call...")
    for n, text in batches(path, size):
        try:
            k.mgmt(".ingest inline into table SalesRaw with (format = 'csv') <|\n" + text)
        except RuntimeError as e:
            fail(f".ingest inline failed after {sent} rows: {e}")
        sent += n
        nbytes += len(text.encode("utf-8"))
        calls += 1
        if calls % 5 == 0:
            print(f"    {sent} rows, {nbytes / 1e6:.1f} MB, {time.time() - started:.0f} s")
    got = k.scalar("SalesRaw | count")
    print(f"Sent {sent} rows ({nbytes / 1e6:.1f} MB) in {calls} calls; SalesRaw has {got}.")
    if got != sent:
        fail(f"SalesRaw has {got} rows but {sent} were sent. Drop it (delete-sample.sh --drop) and load again.")
    for n in (3, 4, 5, 6, 7):
        text = b[n]
        if n == 6:
            # backfill works only when the view is new, and a free cluster
            # asks for async with it, so create it once, in the background.
            text = text.replace(".create-or-alter materialized-view", ".create async ifnotexists materialized-view", 1)
            print("setup.kql block 6 (materialized view LoadedDaily)...")
            try:
                k.mgmt(text)
            except RuntimeError as e:
                print(f"    The database refused the materialized view, so the test goes on without it: {e}")
            continue
        run_block(k, n, text)
    counts(k)


def history(k):
    n = 0
    with open(os.path.join(HERE, "history.kql"), encoding="utf-8") as f:
        for q in f:
            q = q.strip()
            if not q or q.startswith("//"):
                continue
            try:
                k.post("/v2/rest/query", q, readonly=True, app="live-test-history")
            except RuntimeError as e:
                fail(f"history query failed: {q}\n{e}")
            n += 1
    print(f"{n} history queries sent")


def drop(k):
    for cmd in (".drop materialized-view LoadedDaily ifexists",
                ".drop function NetSalesBySegment ifexists",
                ".drop function NetSales ifexists",
                ".drop tables (Customers, Sales, SalesRaw) ifexists"):
        print(cmd)
        try:
            k.mgmt(cmd)
        except RuntimeError as e:
            fail(f"{cmd} failed: {e}")
    print("Dropped the tables, functions and materialized view load made.")


def main():
    if len(sys.argv) < 2 or sys.argv[1] not in ("load", "history", "counts", "drop"):
        fail("usage: CLUSTER=https://<query URI> DATABASE=<db> python load-adx.py load|history|counts|drop [sales.csv.gz]")
    cluster, database = os.environ.get("CLUSTER", ""), os.environ.get("DATABASE", "")
    if not cluster.startswith("https://") or not database:
        fail("Set CLUSTER to the query URI (https://...) and DATABASE to the database name.")
    k = Kusto(cluster, database)
    cmd = sys.argv[1]
    if cmd == "load":
        if len(sys.argv) < 3 or not os.path.isfile(sys.argv[2]):
            fail("give the path to sales.csv or sales.csv.gz (from the kql-sample artifact)")
        load(k, sys.argv[2])
    elif cmd == "history":
        history(k)
    elif cmd == "counts":
        counts(k)
    else:
        drop(k)


if __name__ == "__main__":
    main()
