# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Izusoft Technologies and the Countermark contributors
#
# Loads the KQL live test sample into a Log Analytics workspace, through the
# Logs Ingestion API and the data collection rule create-loganalytics.sh
# made. This script WRITES to that workspace. Countermark itself never does
# this; it only reads. create-loganalytics.sh runs it for you:
#
#   python load-loganalytics.py ingest <endpoint> <DCR immutable ID> sample-loganalytics.csv
#   python load-loganalytics.py count <workspace ID> <rows expected>
#
# ingest sends the rows as JSON in calls of under 1 MB (the API's limit),
# with Status and Amount worked out as setup.kql does. TimeGenerated: the
# workspace replaces a TimeGenerated more than two days before the time it
# receives the row with the time it receives it, and every InvoiceDate in
# the sample is from 2011. So TimeGenerated is the time each call is sent,
# unless InvoiceDate is within the last two days, and InvoiceDate stays a
# column of its own, which is the one the tests read.
#
# count waits until Sales_CL | count shows the rows (new tables can take
# several minutes), for up to 20 minutes.
#
# Sign-in: the Azure CLI's (az login first). Tokens are fetched with
# az account get-access-token, kept in memory and never printed or written.
# Needs only the Python standard library.
import csv
import datetime as dt
import json
import shutil
import subprocess
import sys
import time
import urllib.error
import urllib.request
from decimal import ROUND_HALF_UP, Decimal

STREAM = "Custom-Sales"
MAX_CALL = 900_000  # bytes of JSON a call; the API takes up to 1 MB
COLUMNS = ["Invoice", "StockCode", "Description", "Quantity", "InvoiceDate", "Price", "CustomerId", "Country"]


def fail(msg):
    print(msg, file=sys.stderr)
    sys.exit(1)


def token(resource):
    az = shutil.which("az")
    if not az:
        fail("The Azure CLI (az) isn't on PATH. Install it and run az login.")
    r = subprocess.run([az, "account", "get-access-token", "--resource", resource, "--query", "accessToken", "-o", "tsv"],
                       capture_output=True, text=True)
    if r.returncode != 0 or not r.stdout.strip():
        fail("az account get-access-token failed. Run az login, then try again.\n" + r.stderr.strip())
    return r.stdout.strip()


def status(invoice, qty):
    # As setup.kql: an invoice starting with C is a cancellation; a negative
    # quantity that isn't cancelled is a return.
    if invoice.startswith("C"):
        return "Cancelled"
    if qty < 0:
        return "Returned"
    return "Completed"


def amount(qty, price):
    # round(Quantity * Price, 2), halves away from zero.
    v = (Decimal(qty) * Decimal(price)).quantize(Decimal("0.01"), rounding=ROUND_HALF_UP)
    return float(v) + 0.0  # no -0.0


def record(row, now):
    invoice, stock, desc, qty, date, price, cust, country = row
    q = int(qty)
    p = price or "0"
    when = dt.datetime.fromisoformat(date).replace(tzinfo=dt.timezone.utc)
    tg = when if now - when < dt.timedelta(days=2) else now
    r = {
        "TimeGenerated": tg.strftime("%Y-%m-%dT%H:%M:%SZ"),
        "Invoice": invoice,
        "StockCode": stock,
        "Description": desc,
        "Quantity": q,
        "InvoiceDate": when.strftime("%Y-%m-%dT%H:%M:%SZ"),
        "Price": float(p),
        "Amount": amount(q, p),
        "Status": status(invoice, q),
        "Country": country,
    }
    if cust:
        r["CustomerId"] = int(cust)
    return r


def send(url, body, tok):
    wait = 30
    deadline = time.time() + 15 * 60
    while True:
        req = urllib.request.Request(url, data=body, method="POST", headers={
            "Authorization": "Bearer " + tok,
            "Content-Type": "application/json",
        })
        try:
            with urllib.request.urlopen(req, timeout=120) as res:
                res.read()
                return
        except urllib.error.HTTPError as e:
            detail = e.read().decode("utf-8", "replace")[:600]
            retry = e.code in (403, 429, 500, 502, 503, 504) and time.time() < deadline
            if not retry:
                fail(f"The Logs Ingestion API answered HTTP {e.code}: {detail}")
            if e.code == 403:
                print("    HTTP 403: the role on the data collection rule can take a few minutes to apply. "
                      f"Trying again in {wait} s.", file=sys.stderr)
            else:
                print(f"    HTTP {e.code}, trying again in {wait} s", file=sys.stderr)
            after = e.headers.get("Retry-After")
            time.sleep(int(after) if after and after.isdigit() else wait)
        except urllib.error.URLError as e:
            if time.time() >= deadline:
                fail(f"Can't reach the Logs Ingestion API: {e.reason}")
            time.sleep(wait)


def ingest(endpoint, immutable_id, path):
    url = f"{endpoint.rstrip('/')}/dataCollectionRules/{immutable_id}/streams/{STREAM}?api-version=2023-01-01"
    tok, got_at = token("https://monitor.azure.com"), time.time()
    rows = calls = nbytes = 0
    batch, size = [], 2
    with open(path, newline="", encoding="utf-8") as f:
        r = csv.reader(f)
        if next(r) != COLUMNS:
            fail(f"{path} doesn't have the columns {COLUMNS}: use sample-loganalytics.csv from the kql-sample artifact")

        def flush():
            nonlocal tok, got_at, calls, nbytes, batch, size
            if not batch:
                return
            if time.time() - got_at > 40 * 60:
                tok, got_at = token("https://monitor.azure.com"), time.time()
            body = ("[" + ",".join(batch) + "]").encode("utf-8")
            send(url, body, tok)
            calls += 1
            nbytes += len(body)
            if calls % 10 == 0:
                print(f"    {rows} rows, {nbytes / 1e6:.1f} MB")
            batch, size = [], 2

        for row in r:
            if len(row) != len(COLUMNS):
                fail(f"{path}: a row with {len(row)} columns: {row[:3]}")
            now = dt.datetime.now(dt.timezone.utc).replace(microsecond=0)
            item = json.dumps(record(row, now), ensure_ascii=False, separators=(",", ":"))
            n = len(item.encode("utf-8")) + 1
            if size + n > MAX_CALL:
                flush()
            batch.append(item)
            size += n
            rows += 1
        flush()
    print(f"Sent {rows} rows in {calls} calls: {nbytes} bytes of JSON ({nbytes / 1e6:.1f} MB).")


def count(workspace, expected):
    tok = token("https://api.loganalytics.io")
    url = f"https://api.loganalytics.io/v1/workspaces/{workspace}/query"
    body = json.dumps({"query": "Sales_CL | count", "timespan": "P30D"}).encode("utf-8")
    deadline = time.time() + 20 * 60
    n = None
    while time.time() < deadline:
        req = urllib.request.Request(url, data=body, method="POST", headers={
            "Authorization": "Bearer " + tok, "Content-Type": "application/json"})
        try:
            with urllib.request.urlopen(req, timeout=120) as res:
                out = json.loads(res.read().decode("utf-8"))
            n = out["tables"][0]["rows"][0][0]
        except urllib.error.HTTPError as e:
            # The table isn't queryable until its first rows land.
            print(f"    Sales_CL isn't ready yet (HTTP {e.code})")
        if n is not None:
            print(f"    Sales_CL has {n} rows")
            if n >= expected:
                return
        time.sleep(60)
    fail(f"Sales_CL has {n} rows after 20 minutes, not {expected}. New tables can take longer: run "
         f"python testdata/kql/load-loganalytics.py count {workspace} {expected} again later.")


def main():
    if len(sys.argv) == 5 and sys.argv[1] == "ingest":
        ingest(sys.argv[2], sys.argv[3], sys.argv[4])
    elif len(sys.argv) == 4 and sys.argv[1] == "count":
        count(sys.argv[2], int(sys.argv[3]))
    else:
        fail("usage: python load-loganalytics.py ingest <endpoint> <DCR immutable ID> <csv> | count <workspace ID> <rows>")


if __name__ == "__main__":
    main()
