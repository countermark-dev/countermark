# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 Izusoft Technologies and the Countermark contributors
#
# Makes and deletes the Fabric workspace, Eventhouse and KQL database for
# the KQL live test (option B in README.md), with the Fabric REST API.
# This script WRITES to your Fabric tenant. Countermark itself never does
# this; it only reads. create-eventhouse.sh and delete-eventhouse.sh run it:
#
#   python fabric-eventhouse.py create <capacity name> <workspace name> <eventhouse name>
#   python fabric-eventhouse.py delete <workspace name>
#
# create finds the capacity by name (you must be its admin or a
# contributor), makes the workspace on it if there isn't one with that
# name, makes the Eventhouse if the workspace doesn't have it, and waits
# for its KQL database. It prints three lines, KQL_CLUSTER=, KQL_DATABASE=
# and FABRIC_WORKSPACE_ID=, for out/kusto.env and out/eventhouse.env.
#
# delete deletes the workspace with that name, and everything in it.
#
# Sign-in: the Azure CLI's (az login first). Tokens are fetched with
# az account get-access-token, kept in memory and never printed or written.
# Needs only the Python standard library.
import json
import shutil
import subprocess
import sys
import time
import urllib.error
import urllib.request

API = "https://api.fabric.microsoft.com/v1"
RESOURCE = "https://api.fabric.microsoft.com"


def fail(msg):
    print(msg, file=sys.stderr)
    sys.exit(1)


def token():
    az = shutil.which("az")
    if not az:
        fail("The Azure CLI (az) isn't on PATH. Install it and run az login.")
    r = subprocess.run([az, "account", "get-access-token", "--resource", RESOURCE, "--query", "accessToken", "-o", "tsv"],
                       capture_output=True, text=True)
    if r.returncode != 0 or not r.stdout.strip():
        fail("az account get-access-token failed. Run az login, then try again.\n" + r.stderr.strip())
    return r.stdout.strip()


class Fabric:
    def __init__(self):
        self.tok = token()

    def call(self, method, path, body=None):
        url = path if path.startswith("https://") else API + path
        data = json.dumps(body).encode() if body is not None else None
        req = urllib.request.Request(url, data=data, method=method)
        req.add_header("Authorization", "Bearer " + self.tok)
        if data is not None:
            req.add_header("Content-Type", "application/json")
        try:
            with urllib.request.urlopen(req, timeout=120) as resp:
                raw = resp.read()
                return resp.status, dict(resp.headers), (json.loads(raw) if raw else None)
        except urllib.error.HTTPError as e:
            fail(f"{method} {url.replace(API, '')} failed: HTTP {e.code}\n{e.read().decode(errors='replace')[:800]}")

    def list(self, path):
        out, url = [], path
        while url:
            _, _, body = self.call("GET", url)
            out += body.get("value", [])
            url = body.get("continuationUri")
        return out

    def wait(self, headers):
        # A 202 answer is a long-running operation: poll its Location.
        loc = headers.get("Location") or headers.get("location")
        if not loc:
            return
        for _ in range(120):
            time.sleep(int(headers.get("Retry-After", "5") or 5))
            _, headers2, body = self.call("GET", loc)
            st = (body or {}).get("status", "")
            if st in ("Succeeded", "Completed"):
                return
            if st in ("Failed", "Cancelled"):
                fail("The Fabric operation " + st.lower() + ": " + json.dumps((body or {}).get("error", {})))
        fail("The Fabric operation didn't finish within 10 minutes.")


def by_name(items, name):
    return next((i for i in items if i.get("displayName") == name), None)


def create(capacity, workspace, eventhouse):
    f = Fabric()
    cap = by_name(f.list("/capacities"), capacity)
    if not cap:
        fail(f"No Fabric capacity named {capacity} that you can use. Check that it's running and that you're its admin.")
    if cap.get("state") != "Active":
        fail(f"Capacity {capacity} is {cap.get('state')}. Resume it first.")
    ws = by_name(f.list("/workspaces"), workspace)
    if not ws:
        _, _, ws = f.call("POST", "/workspaces", {"displayName": workspace, "capacityId": cap["id"]})
        print(f"Made workspace {workspace}", file=sys.stderr)
    elif (ws.get("capacityId") or "").lower() != cap["id"].lower():
        f.call("POST", f"/workspaces/{ws['id']}/assignToCapacity", {"capacityId": cap["id"]})
        print(f"Put workspace {workspace} on {capacity}", file=sys.stderr)
    wid = ws["id"]
    eh = by_name(f.list(f"/workspaces/{wid}/eventhouses"), eventhouse)
    if not eh:
        status, headers, _ = f.call("POST", f"/workspaces/{wid}/eventhouses", {"displayName": eventhouse})
        if status == 202:
            f.wait(headers)
        print(f"Made Eventhouse {eventhouse}", file=sys.stderr)
    for _ in range(60):
        eh = by_name(f.list(f"/workspaces/{wid}/eventhouses"), eventhouse)
        if eh:
            _, _, eh = f.call("GET", f"/workspaces/{wid}/eventhouses/{eh['id']}")
            uri = (eh.get("properties") or {}).get("queryServiceUri")
            dbs = [d for d in f.list(f"/workspaces/{wid}/kqlDatabases")
                   if (d.get("properties") or {}).get("parentEventhouseItemId") == eh["id"]]
            if uri and dbs:
                db = by_name(dbs, eventhouse) or dbs[0]
                print(f"KQL_CLUSTER={uri.rstrip('/')}")
                print(f"KQL_DATABASE={db['displayName']}")
                print(f"FABRIC_WORKSPACE_ID={wid}")
                return
        time.sleep(10)
    fail("The Eventhouse has no query URI or KQL database after 10 minutes.")


def delete(workspace):
    f = Fabric()
    ws = by_name(f.list("/workspaces"), workspace)
    if not ws:
        print(f"No workspace named {workspace}. Nothing to delete.")
        return
    f.call("DELETE", f"/workspaces/{ws['id']}")
    print(f"Deleted workspace {workspace} and everything in it.")


if __name__ == "__main__":
    a = sys.argv[1:]
    if len(a) == 4 and a[0] == "create":
        create(a[1], a[2], a[3])
    elif len(a) == 2 and a[0] == "delete":
        delete(a[1])
    else:
        fail(__doc__ or "usage: fabric-eventhouse.py create <capacity> <workspace> <eventhouse> | delete <workspace>")
