#!/usr/bin/env python3
"""Generate dashboard.yaml (the Health / Garmin Grafana dashboard).

Run from this directory: python3 dashboard.py
With a path argument it writes the bare JSON there instead (for trying a
change in a local Grafana before it goes through git).
"""
import json
import os
import sys

HEADER = """\
# Grafana "Health / Garmin": what the owner's watch recorded, read from
# the health archive's read side (read.yaml, health/read.go) through the
# Infinity datasource `health`. Latest figures on top, then the day
# (heart rate, stress and Body Battery, breathing, steps), the night
# (sleep stages, time per stage, Garmin's sleep score, HRV), the long
# run per day, and the recorded activities.
#
# Every panel is one or more GETs against /v1/... with the dashboard's
# time range as ?from=&to= — the read side does the bucketing, so a
# year is as cheap to draw as a day. Days and nights are counted in the
# read side's time zone (-tz), not the browser's.
#
# The JSON is generated — edit dashboard.py next to this file and
# re-run `python3 dashboard.py`; the Grafana UI is for trying things,
# not for saving. Sidecar convention: k8s/apps/monitoring/
# dashboard-topology.yaml.
apiVersion: v1
kind: ConfigMap
metadata:
  name: grafana-dashboard-health
  namespace: health
  labels:
    grafana_dashboard: "1"
  annotations:
    grafana_folder: Health
data:
  health-garmin.json: |
"""

DS = {"type": "yesoreyeram-infinity-datasource", "uid": "health"}

# Garmin's own colours, near enough: the dashboard should read like the
# app it replaces.
DEEP, LIGHT, REM, AWAKE = "#1f4e9e", "#4f9bea", "#b455c9", "#e88ac0"
RED, ORANGE, GREEN, BLUE, GREY = "#e24d42", "#ff9830", "#73bf69", "#5794f2", "#8e8e8e"


def col(selector, text, typ="number"):
    return {"selector": selector, "text": text, "type": typ}


def q(path, columns, ref="A", step=False, time="t"):
    """One GET against the read side for the dashboard's time range."""
    params = [{"key": "from", "value": "${__from}"}, {"key": "to", "value": "${__to}"}]
    if step:
        params.append({"key": "step", "value": "${__interval_ms}"})
    return {
        "refId": ref, "datasource": DS, "type": "json", "source": "url", "format": "table",
        "parser": "backend", "url": path, "root_selector": "",
        "url_options": {"method": "GET", "data": "", "params": params},
        "columns": [col(time, "Time", "timestamp_epoch")] + columns,
    }


def series(metric, text, ref="A", band=False):
    cols = [col("v", text)]
    if band:
        cols += [col("min", text + " min"), col("max", text + " max")]
    return q(f"/v1/series/{metric}", cols, ref=ref, step=True)


def thresholds(*steps):
    return {"mode": "absolute", "steps": [{"color": c, "value": v} for v, c in steps]}


def override(name, *props, regex=False):
    return {"matcher": {"id": "byRegexp" if regex else "byName", "options": name},
            "properties": [{"id": k, "value": v} for k, v in props]}


def colour(name, c):
    return override(name, ("color", {"mode": "fixed", "fixedColor": c}))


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


def stat(title, target, field, unit="none", color=BLUE, steps=None, decimals=None, desc="", graph=False):
    d = {"unit": unit, "color": {"mode": "thresholds" if steps else "fixed", "fixedColor": color}}
    if steps:
        d["thresholds"] = thresholds(*steps)
    if decimals is not None:
        d["decimals"] = decimals
    return {
        "type": "stat", "title": title, "description": desc, "targets": [target],
        "fieldConfig": {"defaults": d, "overrides": []},
        "options": {"reduceOptions": {"calcs": ["lastNotNull"], "fields": f"/^{field}$/", "values": False},
                    "colorMode": "value", "graphMode": "area" if graph else "none", "textMode": "value",
                    "justifyMode": "center"},
    }


def timeseries(title, targets, unit="none", desc="", lo=None, hi=None, bars=False, stack=False,
               fill=10, overrides=(), legend=True, steps=None, points=False, width=1, interval=None):
    custom = {
        "drawStyle": "bars" if bars else "line", "lineWidth": width, "fillOpacity": 80 if bars else fill,
        "showPoints": "always" if points else "never", "pointSize": 4, "spanNulls": False,
        "lineInterpolation": "linear",
        "stacking": {"mode": "normal" if stack else "none", "group": "A"},
        # A gap in the data (watch off the wrist, a night between two
        # days of steps) is a gap, not a line drawn across it.
        "insertNulls": False,
    }
    d = {"unit": unit, "custom": custom, "color": {"mode": "palette-classic"}}
    if lo is not None:
        d["min"] = lo
    if hi is not None:
        d["max"] = hi
    if steps:
        d["thresholds"] = thresholds(*steps)
        d["color"] = {"mode": "thresholds"}
        custom["gradientMode"] = "scheme"
    p = {
        "type": "timeseries", "title": title, "description": desc, "targets": targets,
        "fieldConfig": {"defaults": d, "overrides": list(overrides)},
        "options": {"legend": {"displayMode": "list", "placement": "bottom", "showLegend": legend,
                               "calcs": []},
                    "tooltip": {"mode": "multi", "sort": "none"}},
    }
    if interval:
        p["interval"] = interval
    return p


def band(name, c):
    """Min/max of a series as a faint band behind its mean."""
    return [
        colour(name, c),
        override(f"{name} max", ("custom.lineWidth", 0), ("custom.fillBelowTo", f"{name} min"),
                 ("custom.fillOpacity", 18), ("color", {"mode": "fixed", "fixedColor": c}),
                 ("custom.hideFrom", {"legend": True, "tooltip": False, "viz": False})),
        override(f"{name} min", ("custom.lineWidth", 0), ("custom.fillOpacity", 0),
                 ("color", {"mode": "fixed", "fixedColor": c}),
                 ("custom.hideFrom", {"legend": True, "tooltip": False, "viz": False})),
    ]


# ---------------------------------------------------------------- latest
# A day's row is drawn at its noon, so a bar sits inside its day.
DAILY = lambda *cols: q("/v1/daily", list(cols), time="mid")
SLEEP = lambda *cols: q("/v1/sleep", list(cols))
HRV = lambda *cols: q("/v1/hrv", list(cols))

row("Latest in range")
H = 4
place(stat("Resting HR", DAILY(col("resting_hr", "Resting HR")), "Resting HR", unit="bpm",
           color=RED, desc="The watch's resting heart rate for the last day in range, the figure Garmin shows per day."), 0, 3, H)
place(stat("Sleep score", SLEEP(col("score", "Score")), "Score",
           steps=[(None, RED), (60, ORANGE), (80, GREEN), (90, BLUE)],
           desc="Garmin's overall score for the last night in range (computed on the watch)."), 3, 3, H)
place(stat("Slept", SLEEP(col("asleep_s", "Asleep")), "Asleep", unit="dthms", color=LIGHT,
           desc="Time asleep the last night in range: light + deep + REM, awake time not counted."), 6, 3, H)
place(stat("HRV last night", HRV(col("last_night_avg", "HRV")), "HRV", unit="ms", color=GREEN,
           desc="Average heart rate variability over the last night in range."), 9, 3, H)
place(stat("Body Battery", series("body_battery", "Body Battery"), "Body Battery", decimals=0,
           steps=[(None, RED), (25, ORANGE), (50, GREEN), (75, BLUE)], graph=True,
           desc="Latest Body Battery reading in range."), 12, 3, H)
place(stat("Steps", DAILY(col("steps", "Steps")), "Steps", color=GREEN, decimals=0,
           desc="Steps on the last day in range."), 15, 3, H)
place(stat("Stress (day)", DAILY(col("stress_avg", "Stress")), "Stress", decimals=0,
           steps=[(None, BLUE), (26, ORANGE), (51, "#f2702f"), (76, RED)],
           desc="Mean of the stress readings on the last day in range."), 18, 3, H)
fresh = stat("Newest sample", {**q("/v1/stats", []), "columns": [col("newest", "Newest", "timestamp_epoch")]},
             "Newest", unit="dateTimeFromNow", color=GREY,
             desc="When the newest sample in the archive was recorded, whatever the time range. "
                  "The watch → Gadgetbridge → Syncthing → hourly ingest path is behind when this grows past a few hours.")
place(fresh, 21, 3, H)
_y[0] += H

# ------------------------------------------------------------------- day
row("Through the day")
H = 8
place(timeseries("Heart rate", [series("heart_rate", "Heart rate", band=True)], unit="bpm",
                 overrides=band("Heart rate", RED), legend=False, fill=0,
                 desc="Mean per interval, with the lowest and highest reading as a band."), 0, 12, H)
place(timeseries("Stress and Body Battery",
                 [series("stress", "Stress", "A"), series("body_battery", "Body Battery", "B")],
                 lo=0, hi=100, fill=0,
                 # displayName: two queries in a panel would otherwise be "A Stress", "B Body Battery".
                 overrides=[override("Body Battery", ("color", {"mode": "fixed", "fixedColor": BLUE}),
                                     ("custom.lineWidth", 2), ("displayName", "Body Battery")),
                            override("Stress", ("color", {"mode": "fixed", "fixedColor": ORANGE}),
                                     ("custom.fillOpacity", 25), ("displayName", "Stress"))],
                 desc="Stress 0–100 (the watch has no reading while you move) and Body Battery 0–100."), 12, 12, H)
_y[0] += H
place(timeseries("Steps", [series("steps", "Steps")], bars=True, legend=False, lo=0,
                 overrides=[colour("Steps", GREEN)], interval="15m",
                 desc="Steps per interval (at least 15 minutes), walking and running together."), 0, 12, H)
place(timeseries("Breathing and blood oxygen",
                 [series("respiration", "Respiration", "A"), series("spo2", "SpO2", "B")], fill=0,
                 overrides=[override("Respiration", ("color", {"mode": "fixed", "fixedColor": "#56a64b"}),
                                     ("unit", "none"), ("custom.axisLabel", "breaths / min"),
                                     ("displayName", "Respiration")),
                            override("SpO2", ("color", {"mode": "fixed", "fixedColor": "#37872d"}),
                                     ("unit", "percent"), ("custom.axisPlacement", "right"),
                                     ("min", 80), ("max", 100), ("custom.drawStyle", "points"),
                                     ("custom.pointSize", 3), ("displayName", "SpO2"))],
                 desc="Breaths per minute, and pulse-ox readings (taken while asleep)."), 12, 12, H)
_y[0] += H

# ----------------------------------------------------------------- night
row("Sleep")
stages = {
    "type": "state-timeline", "title": "Sleep stages",
    "description": "Each night's stages as the watch scored them. Zoom into a night to read it.",
    "targets": [q("/v1/sleep/stages", [col("stage", "Stage")])],
    "fieldConfig": {"defaults": {
        "custom": {"fillOpacity": 90, "lineWidth": 0},
        "color": {"mode": "fixed", "fixedColor": "transparent"},
        "mappings": [{"type": "value", "options": {
            "0": {"text": "–", "color": "transparent", "index": 0},
            "1": {"text": "Deep", "color": DEEP, "index": 1},
            "2": {"text": "Light", "color": LIGHT, "index": 2},
            "3": {"text": "REM", "color": REM, "index": 3},
            "4": {"text": "Awake", "color": AWAKE, "index": 4},
        }}]}, "overrides": []},
    "options": {"showValue": "never", "mergeValues": True, "rowHeight": 0.85, "alignValue": "center",
                "legend": {"displayMode": "list", "placement": "bottom", "showLegend": True},
                "tooltip": {"mode": "single"}},
}
place(stages, 0, 24, 5)
_y[0] += 5
H = 8
place(timeseries("Time per stage, by night",
                 [SLEEP(col("deep_s", "Deep"), col("light_s", "Light"), col("rem_s", "REM"), col("awake_s", "Awake"))],
                 unit="dtdurations", bars=True, stack=True, lo=0,
                 overrides=[colour("Deep", DEEP), colour("Light", LIGHT), colour("REM", REM), colour("Awake", AWAKE)],
                 desc="One bar per night, placed at the time you got up."), 0, 12, H)
# Stack from the deepest stage up, whatever order the columns arrive in.
panels[-1]["transformations"] = [{"id": "organize", "options": {"indexByName": {
    "Time": 0, "Deep": 1, "Light": 2, "REM": 3, "Awake": 4}}}]
place(timeseries("Sleep score", [SLEEP(col("score", "Score"), col("quality_score", "Quality"),
                                       col("recovery_score", "Recovery"), col("duration_score", "Duration"))],
                 lo=0, hi=100, points=True, fill=0,
                 overrides=[override("Score", ("custom.lineWidth", 3), ("color", {"mode": "fixed", "fixedColor": BLUE})),
                            colour("Quality", "#8f3bb8"), colour("Recovery", "#37872d"), colour("Duration", GREY)],
                 desc="Garmin's scores per night, as computed on the watch."), 12, 12, H)
_y[0] += H
place(timeseries("HRV status",
                 [HRV(col("last_night_avg", "Last night"), col("weekly_avg", "7-day average"),
                      col("baseline_balanced_lower", "Baseline low"), col("baseline_balanced_upper", "Baseline high"))],
                 unit="ms", points=True, fill=0,
                 overrides=[override("Last night", ("color", {"mode": "fixed", "fixedColor": GREEN}), ("custom.lineWidth", 1)),
                            override("7-day average", ("color", {"mode": "fixed", "fixedColor": BLUE}),
                                     ("custom.lineWidth", 3), ("custom.showPoints", "never")),
                            override("Baseline high", ("custom.lineWidth", 0), ("custom.showPoints", "never"),
                                     ("custom.fillBelowTo", "Baseline low"), ("custom.fillOpacity", 15),
                                     ("color", {"mode": "fixed", "fixedColor": GREY})),
                            override("Baseline low", ("custom.lineWidth", 0), ("custom.showPoints", "never"),
                                     ("color", {"mode": "fixed", "fixedColor": GREY}))],
                 desc="Nightly HRV against the watch's own balanced range (grey band). "
                      "The range appears once the watch has about three weeks of nights."), 0, 12, H)
place(timeseries("HRV through the night", [series("hrv", "HRV", band=True)], unit="ms",
                 overrides=band("HRV", GREEN), legend=False, fill=0, points=False,
                 desc="The watch's 5-minute HRV values while asleep."), 12, 12, H)
_y[0] += H

# ------------------------------------------------------------------ days
row("Day by day")
place(timeseries("Steps per day", [DAILY(col("steps", "Steps"))], bars=True, legend=False, lo=0,
                 overrides=[colour("Steps", GREEN)]), 0, 12, H)
place(timeseries("Resting heart rate",
                 [DAILY(col("resting_hr", "Resting HR"), col("resting_hr_day", "That day alone"))],
                 unit="bpm", points=True, fill=0,
                 overrides=[override("Resting HR", ("color", {"mode": "fixed", "fixedColor": RED}), ("custom.lineWidth", 2)),
                            override("That day alone", ("color", {"mode": "fixed", "fixedColor": GREY}),
                                     ("custom.lineWidth", 1))],
                 desc="\"Resting HR\" is the figure Garmin shows for a day; \"that day alone\" is the "
                      "watch's estimate from that day's readings only."), 12, 12, H)
_y[0] += H
place(timeseries("Heart rate range per day",
                 [DAILY(col("hr_avg", "Heart rate"), col("hr_min", "Heart rate min"), col("hr_max", "Heart rate max"))],
                 unit="bpm", overrides=band("Heart rate", RED), legend=False, fill=0, points=True), 0, 8, H)
place(timeseries("Body Battery range per day",
                 [DAILY(col("body_battery_max", "Charged to"), col("body_battery_min", "Drained to"))],
                 lo=0, hi=100, points=True,
                 overrides=[override("Charged to", ("color", {"mode": "fixed", "fixedColor": BLUE}),
                                     ("custom.fillBelowTo", "Drained to"), ("custom.fillOpacity", 18)),
                            override("Drained to", ("color", {"mode": "fixed", "fixedColor": ORANGE}),
                                     ("custom.fillOpacity", 0))]), 8, 8, H)
place(timeseries("Stress per day", [DAILY(col("stress_avg", "Average stress"))], lo=0, hi=100, bars=True,
                 legend=False, steps=[(None, BLUE), (26, ORANGE), (51, "#f2702f"), (76, RED)]), 16, 8, H)
_y[0] += H

# ------------------------------------------------------------ activities
row("Activities")
# The frame's time column is the start; "Time" is how long it took.
acts = {
    "type": "table", "title": "Recorded activities",
    "description": "Activities started on the watch. Where they went is not served by the read side.",
    "targets": [q("/v1/activities", [
        col("name", "Activity", "string"), col("moving_s", "Time"), col("distance_m", "Distance"),
        col("avg_hr", "Avg HR"), col("max_hr", "Max HR"), col("kcal", "Energy"), col("ascent_m", "Ascent")])],
    "fieldConfig": {"defaults": {"custom": {"align": "auto"}}, "overrides": [
        override("Time", ("unit", "dthms")),
        override("Distance", ("unit", "lengthm")),
        override("Avg HR", ("unit", "bpm")), override("Max HR", ("unit", "bpm")),
        override("Energy", ("unit", "kcal")), override("Ascent", ("unit", "lengthm")),
    ]},
    "options": {"showHeader": True, "sortBy": [{"displayName": "Started", "desc": True}], "cellHeight": "sm"},
    "transformations": [{"id": "organize", "options": {"indexByName": {
        "Started": 0, "Activity": 1, "Time": 2, "Distance": 3, "Avg HR": 4, "Max HR": 5, "Energy": 6, "Ascent": 7}}}],
}
acts["targets"][0]["columns"][0]["text"] = "Started"
place(acts, 0, 24, 7)

dashboard = {
    "uid": "health-garmin",
    "title": "Health / Garmin",
    "tags": ["health", "garmin"],
    "timezone": "browser",
    "editable": True,
    "graphTooltip": 1,
    "refresh": "",
    "schemaVersion": 39,
    "time": {"from": "now-7d", "to": "now"},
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
