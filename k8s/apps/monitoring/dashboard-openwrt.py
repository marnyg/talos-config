#!/usr/bin/env python3
"""Generate dashboard-openwrt.yaml (the Router / OpenWrt Grafana dashboard).

Run from this directory: python3 dashboard-openwrt.py
"""
import json
import os

HEADER = """\
# Grafana "Router / OpenWrt": the LAN router (Linksys MX4200, 10.0.0.1),
# scraped by openwrt-scrapeconfig.yaml (job="openwrt"). Health stats on
# top, then traffic, memory, system, errors, WiFi.
#
# Memory is the reason this dashboard exists: the IPQ8074's ath11k
# driver pins page-allocator memory under traffic that only a reboot
# releases (openwrt repo, NOTES.md). The kernel does not attribute it
# to anything, so "Memory breakdown" plots it as "kernel, unattributed":
# MemTotal minus everything meminfo does account for. That band
# climbing with traffic and never coming down is the leak; Available
# heading for zero is the OOM.
#
# WiFi stations are named by joining their MAC to the router's DHCP
# leases (dhcp_lease_info, a collector the openwrt image adds): the
# lease hostname, else the lease IP, else the MAC (static-IP clients).
#
# The JSON is generated — edit dashboard-openwrt.py next to this file
# and re-run `python3 dashboard-openwrt.py`; the Grafana UI is for
# trying things, not for saving (allowUiUpdates=false). Sidecar
# convention: see dashboard-topology.yaml.
apiVersion: v1
kind: ConfigMap
metadata:
  name: grafana-dashboard-openwrt
  namespace: monitoring
  labels:
    grafana_dashboard: "1"
  annotations:
    grafana_folder: Network
data:
  openwrt.json: |
"""

DS = {"type": "prometheus", "uid": "${datasource}"}
S = 'job="openwrt",instance=~"$instance"'
# Real interfaces only: lo and the switch's MDIO pseudo-device carry nothing.
IFACES = S + ',device!~"lo|miireg"'


def m(name, extra=""):
    """A selector for one metric on the selected router."""
    return f"{name}{{{S}{',' + extra if extra else ''}}}"


def target(expr, legend="", ref="A", instant=False, fmt=None):
    t = {"refId": ref, "datasource": DS, "expr": expr, "legendFormat": legend}
    if instant:
        t.update({"instant": True, "range": False})
    if fmt:
        t["format"] = fmt
    return t


def thresholds(*steps):
    """steps: (value or None, color) pairs, lowest first."""
    return {"mode": "absolute", "steps": [{"value": v, "color": c} for v, c in steps]}


def stat(title, expr, unit, x, y, w=3, h=4, steps=None, decimals=None, desc=""):
    p = {
        "type": "stat",
        "title": title,
        "description": desc,
        "datasource": DS,
        "gridPos": {"x": x, "y": y, "w": w, "h": h},
        "targets": [target(expr, instant=True)],
        "fieldConfig": {
            "defaults": {
                "unit": unit,
                "color": {"mode": "thresholds"},
                "thresholds": thresholds(*(steps or [(None, "text")])),
            },
            "overrides": [],
        },
        "options": {
            "reduceOptions": {"calcs": ["lastNotNull"], "fields": "", "values": False},
            "colorMode": "value",
            "graphMode": "none",
            "textMode": "value",
            "justifyMode": "center",
        },
    }
    if decimals is not None:
        p["fieldConfig"]["defaults"]["decimals"] = decimals
    return p


def ts(title, targets, unit, x, y, w=12, h=8, stack=False, fill=10, overrides=None,
       desc="", minv=None, legend_calcs=("mean", "max", "lastNotNull")):
    custom = {
        "drawStyle": "line",
        "lineWidth": 1,
        "fillOpacity": fill,
        "showPoints": "never",
        "spanNulls": False,
        "stacking": {"mode": "normal" if stack else "none", "group": "A"},
    }
    defaults = {"unit": unit, "custom": custom}
    if minv is not None:
        defaults["min"] = minv
    return {
        "type": "timeseries",
        "title": title,
        "description": desc,
        "datasource": DS,
        "gridPos": {"x": x, "y": y, "w": w, "h": h},
        "targets": targets,
        "fieldConfig": {"defaults": defaults, "overrides": overrides or []},
        "options": {
            "legend": {"displayMode": "table", "placement": "right", "calcs": list(legend_calcs)},
            "tooltip": {"mode": "multi", "sort": "desc"},
        },
    }


def row(title, y):
    return {"type": "row", "title": title, "collapsed": False,
            "gridPos": {"x": 0, "y": y, "w": 24, "h": 1}, "panels": []}


def negative_y(regex):
    """Mirror the series whose name matches regex below the axis (tx under rx)."""
    return {"matcher": {"id": "byRegexp", "options": regex},
            "properties": [{"id": "custom.transform", "value": "negative-Y"}]}


def rate(metric, extra=""):
    return f"rate({m(metric, extra)}[$__rate_interval])"


panels = []
y = 0

# --- Health -----------------------------------------------------------------
MB = 1024 * 1024
panels += [
    stat("Uptime", f"time() - {m('node_boot_time_seconds')}", "s", 0, y, decimals=1),
    stat("Memory available", m("node_memory_MemAvailable_bytes"), "bytes", 3, y,
         steps=[(None, "red"), (20 * MB, "orange"), (40 * MB, "green")],
         desc="MemAvailable. ath11k pins memory under traffic that only a reboot "
              "releases; under ~20 MiB the box is at the OOM edge."),
    stat("Swap (zram) used",
         f"{m('node_memory_SwapTotal_bytes')} - {m('node_memory_SwapFree_bytes')}", "bytes", 6, y,
         steps=[(None, "green"), (16 * MB, "orange"), (96 * MB, "red")]),
    stat("Load (1m)", m("node_load1"), "short", 9, y, decimals=2,
         steps=[(None, "green"), (2, "orange"), (4, "red")]),
    stat("Conntrack used",
         f"{m('node_nf_conntrack_entries')} / {m('node_nf_conntrack_entries_limit')}",
         "percentunit", 12, y, decimals=1,
         steps=[(None, "green"), (0.6, "orange"), (0.85, "red")]),
    stat("WiFi clients", f"sum({m('wifi_stations')})", "short", 15, y),
    stat("WAN link", f"{m('node_network_speed_bytes', 'device=\"wan\"')} * 8", "bps", 18, y,
         steps=[(None, "orange"), (1e9, "green")],
         desc="Negotiated Ethernet speed of the WAN port. 100 Mb/s on a gigabit "
              "uplink usually means a bad cable or a 2-pair link."),
    stat("Hottest sensor", f"max({m('node_thermal_zone_temp')})", "celsius", 21, y, decimals=1,
         steps=[(None, "green"), (75, "orange"), (90, "red")]),
]
y += 4

# --- Traffic ----------------------------------------------------------------
panels.append(row("Traffic", y))
y += 1
panels += [
    ts("WAN throughput", [
        target(f"{rate('node_network_receive_bytes_total', 'device=\"wan\"')} * 8", "download"),
        target(f"{rate('node_network_transmit_bytes_total', 'device=\"wan\"')} * 8", "upload", "B"),
    ], "bps", 0, y, overrides=[negative_y("upload")], minv=None,
       desc="Upload is drawn below the axis."),
    ts("Throughput by interface", [
        target(f"sum by (device) ({rate('node_network_receive_bytes_total', 'device!~\"lo|miireg|wan\"')}) * 8",
               "rx {{device}}"),
        target(f"sum by (device) ({rate('node_network_transmit_bytes_total', 'device!~\"lo|miireg|wan\"')}) * 8",
               "tx {{device}}", "B"),
    ], "bps", 12, y, overrides=[negative_y("tx .*")],
       desc="rx above the axis, tx below. phy0 = 5 GHz ch 36, phy1 = 2.4 GHz, "
            "phy2 = 5 GHz ch 149; lan1-3 are the switch ports; br-lan is the "
            "routed LAN (everything that crosses to WAN or the router itself)."),
]
y += 8

# --- Memory -----------------------------------------------------------------
panels.append(row("Memory", y))
y += 1
mem = lambda f: m(f"node_memory_{f}_bytes")
UNATTRIBUTED = (
    f"{mem('MemTotal')} - {mem('MemFree')} - {mem('Buffers')} - {mem('Cached')}"
    f" - {mem('AnonPages')} - {mem('Slab')} - {mem('PageTables')}"
    f" - {mem('KernelStack')} - {mem('Percpu')}"
)
panels += [
    ts("Memory breakdown", [
        target(UNATTRIBUTED, "kernel, unattributed (ath11k)", "A"),
        target(mem("Slab"), "slab", "B"),
        target(mem("AnonPages"), "userspace (anon)", "C"),
        target(f"{mem('Cached')} + {mem('Buffers')}", "page cache", "D"),
        target(f"{mem('PageTables')} + {mem('KernelStack')} + {mem('Percpu')}", "kernel, other", "E"),
        target(mem("MemFree"), "free", "F"),
    ], "bytes", 0, y, w=16, h=9, stack=True, fill=60, minv=0,
       desc="Stacks to MemTotal. 'kernel, unattributed' is what meminfo does not "
            "account for: on this board, almost entirely ath11k RX buffer pages."),
    ts("Available vs swap", [
        target(mem("MemAvailable"), "available"),
        target(f"{mem('SwapTotal')} - {mem('SwapFree')}", "swap used", "B"),
    ], "bytes", 16, y, w=8, h=9, minv=0,
       overrides=[{"matcher": {"id": "byName", "options": "available"},
                   "properties": [{"id": "custom.thresholdsStyle", "value": {"mode": "line+area"}},
                                  {"id": "thresholds", "value": thresholds((None, "red"), (20 * MB, "transparent"))}]}],
       legend_calcs=("min", "lastNotNull")),
]
y += 9

# --- System -----------------------------------------------------------------
panels.append(row("System", y))
y += 1
panels += [
    ts("CPU by mode", [
        target(f"sum by (mode) ({rate('node_cpu_seconds_total', 'mode!=\"idle\"')})"
               f" / scalar(count(count by (cpu) ({m('node_cpu_seconds_total')})))", "{{mode}}"),
    ], "percentunit", 0, y, w=8, stack=True, fill=40, minv=0,
       desc="Share of all 4 cores. softirq is packet processing."),
    ts("Conntrack entries", [
        target(m("node_nf_conntrack_entries"), "entries"),
        target(m("node_nf_conntrack_entries_limit"), "limit", "B"),
    ], "short", 8, y, w=8, minv=0, legend_calcs=("max", "lastNotNull")),
    ts("Temperatures", [
        target(m("node_thermal_zone_temp"), "{{type}}"),
    ], "celsius", 16, y, w=8, fill=0, legend_calcs=("max", "lastNotNull")),
]
y += 8

# --- Errors -----------------------------------------------------------------
panels.append(row("Errors and drops", y))
y += 1
panels += [
    ts("Interface drops and errors", [
        target(f"sum by (device) ({rate('node_network_receive_drop_total', 'device!~\"lo|miireg\"')}) > 0",
               "rx drop {{device}}"),
        target(f"sum by (device) ({rate('node_network_transmit_drop_total', 'device!~\"lo|miireg\"')}) > 0",
               "tx drop {{device}}", "B"),
        target(f"sum by (device) ({rate('node_network_receive_errs_total', 'device!~\"lo|miireg\"')}) > 0",
               "rx err {{device}}", "C"),
        target(f"sum by (device) ({rate('node_network_transmit_errs_total', 'device!~\"lo|miireg\"')}) > 0",
               "tx err {{device}}", "D"),
    ], "pps", 0, y, fill=0, minv=0, desc="Only series that are non-zero are drawn."),
    ts("UDP errors", [
        target(f"rate({m('node_netstat_Udp_RcvbufErrors')}[$__rate_interval])", "receive buffer full"),
        target(f"rate({m('node_netstat_Udp_InErrors')}[$__rate_interval])", "in errors", "B"),
        target(f"rate({m('node_netstat_Udp_SndbufErrors')}[$__rate_interval])", "send buffer full", "C"),
    ], "pps", 12, y, fill=0, minv=0,
       desc="Receive-buffer-full on the router itself is mostly dnsmasq "
            "under a burst of queries."),
]
y += 8

# --- WiFi -------------------------------------------------------------------
panels.append(row("WiFi", y))
y += 1
RADIO = f"max by (ifname, channel, frequency) ({m('wifi_network_noise_dbm')})"


def named(expr):
    """Add hostname/ip from the DHCP lease of each station's MAC, and a
    `client` label: hostname, else ip, else mac. Stations without a lease
    (static IP) pass through unjoined instead of vanishing."""
    lease = f"topk by (mac) (1, {m('dhcp_lease_info')})"
    x = f"({expr} * on (mac) group_left (hostname, ip) {lease}) or on (mac, ifname) {expr}"
    for src in ("mac", "ip", "hostname"):  # later wins, when non-empty
        x = f'label_replace({x}, "client", "$1", "{src}", "(.+)")'
    return x


panels += [
    ts("Clients per radio", [
        target(f"sum by (ifname, channel) ({m('wifi_stations')} * on (ifname) group_left (channel) "
               f"({RADIO} * 0 + 1))", "ch {{channel}} ({{ifname}})"),
    ], "short", 0, y, w=8, stack=True, fill=40, minv=0, legend_calcs=("max", "lastNotNull")),
    ts("Noise floor per radio", [
        target(m("wifi_network_noise_dbm"), "ch {{channel}} ({{ifname}})"),
    ], "dBm", 8, y, w=8, fill=0, legend_calcs=("mean", "max")),
    ts("Client signal", [
        target(named(m("wifi_station_signal_dbm")), "{{client}} ({{ifname}})"),
    ], "dBm", 16, y, w=8, fill=0, legend_calcs=("lastNotNull",)),
]
y += 8

STATION_COLS = [
    ("wifi_station_signal_dbm", "Signal"),
    ("wifi_station_receive_kilobits_per_second", "RX PHY rate"),
    ("wifi_station_transmit_kilobits_per_second", "TX PHY rate"),
    ("wifi_station_inactive_milliseconds", "Inactive"),
]
panels.append({
    "type": "table",
    "title": "Stations",
    "description": "One row per associated client. PHY rates are the last negotiated "
                   "link rates, not throughput.",
    "datasource": DS,
    "gridPos": {"x": 0, "y": y, "w": 24, "h": 8},
    "targets": [target(f"max by (client, ip, mac, ifname) ({named(m(name))})", ref=chr(65 + i), instant=True, fmt="table")
                for i, (name, _) in enumerate(STATION_COLS)],
    "transformations": [
        {"id": "merge", "options": {}},
        {"id": "organize", "options": {
            "excludeByName": {"Time": True},
            "indexByName": {"client": 0, "ip": 1, "mac": 2, "ifname": 3,
                            "Value #A": 4, "Value #B": 5, "Value #C": 6, "Value #D": 7},
            "renameByName": {"client": "Client", "ip": "IP", "mac": "MAC", "ifname": "Radio",
                             **{f"Value #{chr(65 + i)}": label for i, (_, label) in enumerate(STATION_COLS)}},
        }},
    ],
    "fieldConfig": {
        "defaults": {"custom": {"align": "auto"}},
        "overrides": [
            {"matcher": {"id": "byName", "options": "Signal"}, "properties": [
                {"id": "unit", "value": "dBm"},
                {"id": "custom.cellOptions", "value": {"type": "color-text"}},
                {"id": "thresholds", "value": thresholds((None, "red"), (-75, "orange"), (-65, "green"))}]},
            {"matcher": {"id": "byName", "options": "RX PHY rate"}, "properties": [{"id": "unit", "value": "Kbits"}]},
            {"matcher": {"id": "byName", "options": "TX PHY rate"}, "properties": [{"id": "unit", "value": "Kbits"}]},
            {"matcher": {"id": "byName", "options": "Inactive"}, "properties": [{"id": "unit", "value": "ms"}]},
        ],
    },
    "options": {"showHeader": True, "sortBy": [{"displayName": "Signal", "desc": True}]},
})

dashboard = {
    "uid": "router-openwrt",
    "title": "Router / OpenWrt",
    "tags": ["router", "openwrt", "network"],
    "timezone": "browser",
    "editable": True,
    "graphTooltip": 1,
    "refresh": "30s",
    "schemaVersion": 39,
    "time": {"from": "now-24h", "to": "now"},
    "templating": {"list": [
        {"name": "datasource", "type": "datasource", "query": "prometheus", "label": "Data source",
         "current": {"text": "Prometheus", "value": "prometheus"}, "hide": 0},
        {"name": "instance", "type": "query", "label": "Router", "datasource": DS,
         "query": {"query": 'label_values(node_openwrt_info{job="openwrt"}, instance)', "refId": "inst"},
         "definition": 'label_values(node_openwrt_info{job="openwrt"}, instance)',
         "refresh": 2, "sort": 1, "multi": False, "includeAll": False},
    ]},
    "panels": panels,
}

for i, p in enumerate(dashboard["panels"], start=1):
    p["id"] = i

body = json.dumps(dashboard, indent=2, ensure_ascii=False)
out = os.path.join(os.path.dirname(os.path.abspath(__file__)), "dashboard-openwrt.yaml")
with open(out, "w") as f:
    f.write(HEADER + "".join("    " + l + "\n" for l in body.splitlines()))
print("wrote", out)
