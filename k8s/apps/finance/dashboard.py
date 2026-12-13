#!/usr/bin/env python3
"""Generate dashboard.yaml (the Finance / Bank Grafana dashboard).

Run from this directory: python3 dashboard.py
With a path argument it writes the bare JSON there instead (for trying a
change in a local Grafana before it goes through git).
"""
import json
import os
import sys

HEADER = """\
# Grafana "Finance / Bank": what the owner's bank reported, read from
# the bank record's read side (read.yaml, finance/read.go) through the
# Infinity datasource `finance`. On top whether the capturer is well
# and what the accounts hold, then where the money went by the bank's
# own categories, the ledger itself, and the balances since capture
# began.
#
# Every panel is one GET against /v1/... with the dashboard's time
# range as ?from=&to= (epoch ms; the read side turns them into days in
# its own zone). The sums are done there, in øre.
#
# Read it for what it is: the categories are the bank's opinion, and a
# transfer between the owner's own accounts is money out of one and
# into the other — nothing here nets those out.
#
# The JSON is generated — edit dashboard.py next to this file and
# re-run `python3 dashboard.py`; the Grafana UI is for trying things,
# not for saving. Sidecar convention: k8s/apps/monitoring/
# dashboard-topology.yaml.
apiVersion: v1
kind: ConfigMap
metadata:
  name: grafana-dashboard-finance
  namespace: finance
  labels:
    grafana_dashboard: "1"
  annotations:
    grafana_folder: Finance
data:
  finance-bank.json: |
"""

DS = {"type": "yesoreyeram-infinity-datasource", "uid": "finance"}
RED, ORANGE, GREEN, BLUE = "#e24d42", "#ff9830", "#73bf69", "#5794f2"
KR = "currencyNOK"


def col(selector, text, typ="number"):
    return {"selector": selector, "text": text, "type": typ}


def q(path, columns, ranged=True, extra=()):
    """One GET against the read side. columns=[] takes every field as it comes."""
    params = [{"key": k, "value": v} for k, v in extra]
    if ranged:
        params += [{"key": "from", "value": "${__from}"}, {"key": "to", "value": "${__to}"}]
    return {
        "refId": "A", "datasource": DS, "type": "json", "source": "url", "format": "table",
        "parser": "backend", "url": path, "root_selector": "",
        "url_options": {"method": "GET", "data": "", "params": params},
        "columns": columns,
    }


def thresholds(*steps):
    return {"mode": "absolute", "steps": [{"color": c, "value": v} for v, c in steps]}


def override(name, *props):
    return {"matcher": {"id": "byName", "options": name},
            "properties": [{"id": k, "value": v} for k, v in props]}


# A wide answer carries its time as the number `t` and a label `month`;
# the fields in between are the series.
AS_TIME = [
    {"id": "convertFieldType", "options": {"fields": {}, "conversions": [{"targetField": "t", "destinationType": "time"}]}},
    {"id": "organize", "options": {"excludeByName": {"month": True}, "renameByName": {"t": "Time"}}},
]

panels = []
_y = [0]


def row(title):
    panels.append({"type": "row", "title": title, "collapsed": False,
                   "gridPos": {"h": 1, "w": 24, "x": 0, "y": _y[0]}})
    _y[0] += 1


def place(p, x, w, h):
    p["gridPos"] = {"h": h, "w": w, "x": x, "y": _y[0]}
    p["datasource"] = DS
    panels.append(p)
    return p


def stat(title, field, text, steps, unit="none", desc=""):
    return {
        "type": "stat", "title": title, "description": desc,
        "targets": [q("/v1/status", [col(field, text)], ranged=False)],
        "fieldConfig": {"defaults": {"unit": unit, "color": {"mode": "thresholds"}, "thresholds": thresholds(*steps)},
                        "overrides": []},
        "options": {"reduceOptions": {"calcs": ["lastNotNull"], "fields": "", "values": False},
                    "colorMode": "value", "graphMode": "none", "textMode": "value", "justifyMode": "center"},
    }


def table(title, target, overrides=(), order=None, sort=None, desc="", filterable=False):
    p = {
        "type": "table", "title": title, "description": desc, "targets": [target],
        "fieldConfig": {"defaults": {"custom": {"align": "auto", "filterable": filterable}}, "overrides": list(overrides)},
        "options": {"showHeader": True, "cellHeight": "sm", "sortBy": [sort] if sort else []},
    }
    if order:
        p["transformations"] = [{"id": "organize", "options": {"indexByName": {n: i for i, n in enumerate(order)}}}]
    return p


def stacked(title, target, desc="", bars=True, stack=True):
    custom = {
        "drawStyle": "bars" if bars else "line", "lineWidth": 1, "fillOpacity": 80 if bars else 0,
        "showPoints": "never", "spanNulls": True,
        "lineInterpolation": "linear" if bars else "stepAfter",
        "stacking": {"mode": "normal" if stack else "none", "group": "A"},
    }
    return {
        "type": "timeseries", "title": title, "description": desc, "targets": [target],
        "transformations": AS_TIME,
        "fieldConfig": {"defaults": {"unit": KR, "decimals": 0, "custom": custom, "color": {"mode": "palette-classic"}},
                        "overrides": []},
        "options": {"legend": {"displayMode": "table", "placement": "right", "showLegend": True,
                               "calcs": ["sum"] if bars else ["lastNotNull"], "sortBy": "Total" if bars else "Last *",
                               "sortDesc": True},
                    "tooltip": {"mode": "multi", "sort": "desc"}},
    }


# ------------------------------------------------------------------- now
row("Now")
place(stat("Since the last complete run", "last_ok_age_hours", "Hours",
           [(None, GREEN), (7, ORANGE), (13, RED)], unit="h",
           desc="The capturer reads the bank every 6 hours. -1: no complete run yet."), 0, 4, 5)
place(stat("Bank login, days left", "login_days_left", "Days",
           [(None, RED), (14, ORANGE), (30, GREEN)],
           desc="The BankID login behind the capturer ends 365 days after it was made. "
                "Log in again before it does: finance/README.md."), 4, 4, 5)
place(stat("Needs a login", "needs_login", "Needs login", [(None, GREEN), (1, RED)],
           desc="1: the bank refused the refresh token; nothing is captured until the owner logs in."), 8, 3, 5)
place(stat("Rows", "transactions", "Rows", [(None, BLUE)]), 11, 3, 5)
place(stat("Pending", "pending", "Pending", [(None, BLUE)],
           desc="Rows the bank has not booked yet. They are replaced on every run."), 14, 2, 5)
place(table("Accounts", q("/v1/accounts", [
    col("account", "Account", "string"), col("type", "Type", "string"), col("balance", "Balance"),
    col("available", "Available"), col("as_of", "As of", "timestamp")], ranged=False),
    overrides=[override("Balance", ("unit", KR)), override("Available", ("unit", KR))],
    order=["Account", "Type", "Balance", "Available", "As of"]), 16, 8, 5)
_y[0] += 5

# ------------------------------------------------------------- categories
row("Where it went")
place(stacked("Out per month, by the bank's category", q("/v1/months", [], extra=[("wide", "out")]),
              desc="Money leaving the accounts, summed per calendar month. A transfer to the owner's own "
                   "savings is money out here too."), 0, 16, 11)
place(table("By category, in the range", q("/v1/categories", [
    col("category", "Category", "string"), col("out", "Out"), col("in", "In"), col("net", "Net"), col("count", "Rows")]),
    overrides=[override("Out", ("unit", KR), ("decimals", 0),
                        ("custom.cellOptions", {"type": "gauge", "mode": "basic", "valueDisplayMode": "text"}),
                        ("color", {"mode": "fixed", "fixedColor": ORANGE}), ("min", 0)),
               override("In", ("unit", KR), ("decimals", 0)), override("Net", ("unit", KR), ("decimals", 0))],
    order=["Category", "Out", "In", "Net", "Rows"], sort={"displayName": "Out", "desc": True}), 16, 8, 11)
_y[0] += 11
place(stacked("In per month, by the bank's category", q("/v1/months", [], extra=[("wide", "in")])), 0, 24, 8)
_y[0] += 8

# ----------------------------------------------------------------- ledger
row("Ledger")
place(table("Transactions", q("/v1/transactions", [
    col("date", "Day", "string"), col("account", "Account", "string"), col("text", "Text", "string"),
    col("amount", "Amount"), col("category", "Category", "string"), col("subcategory", "Subcategory", "string"),
    col("type", "Type", "string"), col("counterparty", "Counterparty", "string"), col("message", "Message", "string"),
    col("status", "Status", "string")]),
    overrides=[override("Amount", ("unit", KR), ("decimals", 2),
                        ("custom.cellOptions", {"type": "color-text"}), ("color", {"mode": "thresholds"}),
                        ("thresholds", thresholds((None, RED), (0, GREEN)))),
               override("Text", ("custom.minWidth", 260))],
    order=["Day", "Account", "Text", "Amount", "Category", "Subcategory", "Type", "Counterparty", "Message", "Status"],
    sort={"displayName": "Day", "desc": True}, filterable=True,
    desc="Every row the bank reports for the range, newest first. The column headers filter."), 0, 24, 16)
_y[0] += 16

# --------------------------------------------------------------- balances
row("Balances")
place(stacked("Balance per account", q("/v1/balances", [], ranged=False, extra=[("wide", "1")]), bars=False, stack=False,
              desc="The bank reports the current balance only, so this begins with the first capture: "
                   "one reading per run in which a balance moved."), 0, 24, 8)
_y[0] += 8

dashboard = {
    "uid": "finance-bank",
    "title": "Finance / Bank",
    "tags": ["finance"],
    "timezone": "browser",
    "editable": True,
    "graphTooltip": 1,
    "refresh": "",
    "schemaVersion": 39,
    "time": {"from": "now-1y", "to": "now"},
    "timepicker": {"quick_ranges": []},
    "templating": {"list": []},
    "panels": panels,
}

for i, p in enumerate(dashboard["panels"], start=1):
    p["id"] = i

body = json.dumps(dashboard, indent=2, ensure_ascii=False)
if len(sys.argv) > 1:
    with open(sys.argv[1], "w") as f:
        f.write(body + "\n")
    print("wrote", sys.argv[1])
else:
    out = os.path.join(os.path.dirname(os.path.abspath(__file__)), "dashboard.yaml")
    with open(out, "w") as f:
        f.write(HEADER + "".join("    " + l + "\n" for l in body.splitlines()))
    print("wrote", out)
