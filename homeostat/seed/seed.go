// Package seed is the homeostat's first loops, shipped as proposals:
// nothing here is active until the owner decides (invariant 2), and
// approving one creates its loop in shadow (invariant 9). The loops
// bind to the real services of this cluster, so the first boot shows
// real numbers; seed_test.go proves every binding against a fixture of
// the real answer's shape.
//
// Install is safe on every boot: a proposal already in the ledger —
// open, approved, rejected or expired — is not raised again.
package seed

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/marnyg/talos-config/homeostat/effector"
	"github.com/marnyg/talos-config/homeostat/model"
	"github.com/marnyg/talos-config/homeostat/sensor"
	"github.com/marnyg/talos-config/homeostat/sensor/httpjson"
	"github.com/marnyg/talos-config/homeostat/sensor/prom"
	"github.com/marnyg/talos-config/homeostat/sensor/self"
)

// Config is what only the owner knows. Every field is optional: a
// proposal whose config is missing is not offered.
type Config struct {
	// Lat, Lon place the snow forecast; both zero means unset (no one
	// parks a car at 0°N 0°E).
	Lat, Lon float64
	// Account is the bank account the cash buffer is, as finance-read's
	// /v1/balances names it in its "account" field.
	Account string
	// Vacuum is the robot vacuum's Home Assistant entity id
	// (vacuum.<name>), as the owner reads it in Home Assistant: the
	// floors loop (floors.go).
	Vacuum string
	// Repo is the code domain's repository on GitHub, "owner/name":
	// the main-deployable and lock-age loops read it (code.go).
	Repo string
	// ForgeRepo is the same repository as the parent's forge names it,
	// "owner/name": what an agent session clones and opens its PR on.
	ForgeRepo string
}

// The services of this cluster the seed binds to.
const (
	OpenRouter   = "https://openrouter.ai/api/v1"
	FinanceRead  = "http://finance-read.finance.svc:8081"
	HealthRead   = "http://health-read.health.svc:8081"
	Workouts     = "http://workouts.workouts.svc:8080"
	Prometheus   = "http://kps-prometheus.monitoring.svc:9090"
	Alertmanager = "http://kps-alertmanager.monitoring.svc:9093"
	MetNo        = "https://api.met.no/weatherapi/locationforecast/2.0/compact"
	// UserAgent identifies the homeostat to met.no, whose terms refuse
	// an anonymous client.
	UserAgent = "homeostat/1 github.com/marnyg/talos-config"
)

// Secret NAMES the bindings use (invariant 4): files in the mounted
// secrets directory, which k8s/apps/homeostat must provide.
const (
	SecretOpenRouter = "openrouter"
	SecretFinance    = "finance-read"
	SecretHealth     = "health-read"
)

// Budget loop ids: every other loop's nudge costs attention.
const (
	Attention model.LoopID = "attention"
	Tokens    model.LoopID = "tokens"
)

// Actor is who raises the seed proposals.
var Actor = model.System("seed")

// Plain words reused on the cards.
const (
	guess      = "The numbers are a first guess: change them once you have seen it run for a while."
	needBudget = "Each nudge costs 1 from the attention budget, so approve the budgets first."
	inShadow   = "It starts in shadow: you see what it would have sent before it sends anything."
)

const day = 24 * time.Hour

// perHour is the scale that turns seconds into hours.
var perHour = strconv.FormatFloat(1.0/3600, 'g', -1, 64)

func d(v time.Duration) model.Duration { return model.Duration(v) }

// nudge is the first grant of a household or cluster loop: tell the
// human, at most once per cooldown, for one unit of attention.
func nudge(cooldown time.Duration, tags string) []model.Grant {
	return []model.Grant{{
		Effector: effector.Notify,
		Params:   map[string]string{"tags": tags},
		Tier:     model.Remind,
		Cost:     map[model.LoopID]float64{Attention: 1},
		Cooldown: d(cooldown),
	}}
}

func band(comfort, viable, hysteresis float64) *model.Band {
	return &model.Band{Comfort: comfort, Viable: viable, Hysteresis: hysteresis}
}

func httpJSON(every time.Duration, p map[string]string) model.SensorBinding {
	return model.SensorBinding{Kind: httpjson.Kind, Params: p, Every: d(every)}
}

func promQL(every time.Duration, query string) model.SensorBinding {
	return model.SensorBinding{Kind: prom.Kind, Params: map[string]string{"url": Prometheus, "query": query}, Every: d(every)}
}

func selfReport() model.SensorBinding { return model.SensorBinding{Kind: sensor.SelfReport} }

// Proposals are the seed's questions for this config, budgets first.
func Proposals(cfg Config) []model.Proposal {
	var out []model.Proposal

	// ---- self: the budgets, one proposal, first ----------------------
	attention := model.Loop{
		ID: Attention, Domain: model.Self, Budget: true,
		Title: "Attention",
		Why:   "How many nudges reached you today: every other loop's nudge spends from it, so the system stops talking before it becomes noise.",
		Unit:  "nudges",
		Sensor: model.SensorBinding{Kind: self.Kind, Params: map[string]string{"metric": self.NotificationsToday},
			Every: d(time.Minute)},
		Drift: model.Drift{Kind: model.Hold, StaleAfter: d(time.Hour)},
		Band:  band(4, 8, 0.1),
	}
	tokens := model.Loop{
		ID: Tokens, Domain: model.Self, Budget: true,
		Title:  "Model spend today",
		Why:    "What the models cost today on OpenRouter: past its edge every model call stops, so a runaway conversation cannot run up a bill.",
		Unit:   "USD",
		Sensor: httpJSON(15*time.Minute, map[string]string{"url": OpenRouter + "/key", "secret": SecretOpenRouter, "path": "data.usage_daily"}),
		Drift:  model.Drift{Kind: model.Hold, StaleAfter: d(2 * time.Hour)},
		Band:   band(1, 3, 0.1),
	}
	out = append(out, model.Proposal{
		ID: "seed-budgets", Kind: "loop-set",
		Title: "Set the two budgets: at most 4 nudges and 1 USD of model spend a day?",
		Why: "Approve this first: every other loop's nudge costs attention, and none of them can be approved before the attention budget exists. " +
			"Past 8 nudges or 3 USD a day the system holds back. " + guess,
		Evidence: append(facts(attention), facts(tokens)...),
		Effect:   []model.Event{set(attention), set(tokens)},
	})

	// ---- self --------------------------------------------------------
	out = append(out, loopProposal("Watch the OpenRouter credit left?", model.Loop{
		ID: "credit", Domain: model.Self,
		Title: "OpenRouter credit left",
		Why:   "When the prepaid credit runs out every model call fails, so top it up before it does.",
		Unit:  "USD",
		Sensor: httpJSON(6*time.Hour, map[string]string{"url": OpenRouter + "/credits", "secret": SecretOpenRouter,
			"path": "data.total_credits", "minus": "data.total_usage"}),
		Drift:  model.Drift{Kind: model.Hold, StaleAfter: d(day)},
		Band:   band(10, 2, 0.2),
		Grants: nudge(day, "money_with_wings"),
	}))

	// ---- household ---------------------------------------------------
	out = append(out, loopProposal("Keep track of days since your last haircut?", model.Loop{
		ID: "haircut", Domain: model.Household,
		Title:  "Haircut",
		Why:    "A haircut is easy to put off until it is overdue; counting the days makes it a choice.",
		Unit:   "days",
		Sensor: selfReport(),
		Drift:  model.Drift{Kind: model.Linear, Rate: 1, StaleAfter: d(30 * day)},
		Band:   band(35, 56, 0.2),
		Grants: nudge(day, "scissors"),
	}))
	out = append(out, loopProposal("Keep track of days since the last laundry?", model.Loop{
		ID: "laundry", Domain: model.Household,
		Title:  "Laundry",
		Why:    "Running out of clean clothes is avoidable when the days since the last wash are counted.",
		Unit:   "days",
		Sensor: selfReport(),
		Drift:  model.Drift{Kind: model.Linear, Rate: 1, StaleAfter: d(14 * day)},
		Band:   band(5, 9, 0.2),
		Grants: nudge(day, "shirt"),
	}))
	out = append(out, loopProposal("Watch your steps over the last week?", model.Loop{
		ID: "steps", Domain: model.Household,
		Title: "Steps, 7-day mean",
		Why:   "Daily movement is the cheapest health habit, and the watch already counts it; a week's mean does not breach every morning the way today's running count would.",
		Unit:  "steps/day",
		// One row per local day, oldest first, today's included; the
		// mean of the last seven rows that have a step count.
		Sensor: httpJSON(time.Hour, map[string]string{"url": HealthRead + "/v1/daily", "secret": SecretHealth,
			"path": "*.steps", "tail": "7", "reduce": "avg"}),
		Drift:  model.Drift{Kind: model.Hold, StaleAfter: d(day)},
		Band:   band(7000, 3000, 0.1),
		Grants: nudge(day, "athletic_shoe"),
	}))
	out = append(out, loopProposal("Watch how long you sleep?", model.Loop{
		ID: "sleep", Domain: model.Household,
		Title: "Sleep",
		Why:   "Short nights add up before they are felt, and the watch already measures them.",
		Unit:  "hours",
		// One row per night, placed at the time it ended, oldest first:
		// the last is last night. asleep_s is seconds asleep.
		Sensor: httpJSON(2*time.Hour, map[string]string{"url": HealthRead + "/v1/sleep", "secret": SecretHealth,
			"path": "*.asleep_s", "reduce": "last", "scale": perHour}),
		Drift:  model.Drift{Kind: model.Hold, StaleAfter: d(36 * time.Hour)},
		Band:   band(7, 5.5, 0.1),
		Grants: nudge(day, "sleeping"),
	}))
	out = append(out, loopProposal("Watch days since your last workout?", model.Loop{
		ID: "training", Domain: model.Household,
		Title: "Training",
		Why:   "Strength comes from training regularly, and a gap grows quietly.",
		Unit:  "days",
		Sensor: httpJSON(3*time.Hour, map[string]string{"url": Workouts + "/api/summary",
			"path": "days_since_last"}),
		Drift:  model.Drift{Kind: model.Hold, StaleAfter: d(day)},
		Band:   band(3, 7, 0.2),
		Grants: nudge(day, "muscle"),
	}))
	if cfg.Account != "" {
		path := "*.balance"
		if !strings.ContainsAny(cfg.Account, "[]=") {
			// Belt and braces: the server filters by ?account=, and the
			// path keeps only that account's rows even if it did not.
			path = "[account=" + cfg.Account + "].balance"
		}
		out = append(out, loopProposal("Watch the cash buffer in "+cfg.Account+"?", model.Loop{
			ID: "cash-buffer", Domain: model.Household,
			Title: "Cash buffer",
			Why:   "A buffer on the account turns a surprise bill into an inconvenience instead of a problem.",
			Unit:  "kr",
			Sensor: httpJSON(6*time.Hour, map[string]string{
				"url":    FinanceRead + "/v1/balances?" + url.Values{"account": {cfg.Account}}.Encode(),
				"secret": SecretFinance, "path": path, "reduce": "last"}),
			Drift:  model.Drift{Kind: model.Hold, StaleAfter: d(2 * day)},
			Band:   band(20000, 5000, 0.1),
			Grants: nudge(day, "moneybag"),
		}))
	}
	if cfg.Lat != 0 || cfg.Lon != 0 {
		// met.no refuses more than four decimals.
		q := url.Values{"lat": {strconv.FormatFloat(cfg.Lat, 'f', 4, 64)}, "lon": {strconv.FormatFloat(cfg.Lon, 'f', 4, 64)}}
		snow := model.Loop{
			ID: "snow-forecast", Domain: model.Household,
			Title: "Coldest hour in the next day",
			Why:   "Below about 1 °C precipitation comes as snow, which is when the car must not be in the plough's way.",
			Unit:  "°C",
			Sensor: httpJSON(time.Hour, map[string]string{"url": MetNo + "?" + q.Encode(), "user_agent": UserAgent,
				"path": "properties.timeseries.*.data.instant.details.air_temperature", "limit": "24", "reduce": "min"}),
			Drift: model.Drift{Kind: model.Hold, StaleAfter: d(6 * time.Hour)},
		}
		car := model.Loop{
			ID: "car-parked-for-snow", Domain: model.Household,
			Title: "Car parked for snow",
			Why:   "When snow is forecast the car has to be parked out of the plough's way, or it is buried or towed.",
			Unit:  yesNo,
			// A self-report goes stale in half a day: the car moves, so
			// last night's "parked" says little about tonight.
			Sensor:  selfReport(),
			Drift:   model.Drift{Kind: model.Hold, StaleAfter: d(12 * time.Hour)},
			Band:    band(1, 0, 0),
			Context: []model.ContextRule{{When: model.Condition{Loop: snow.ID, Op: "<", Value: 1}, Effect: model.Activate}},
			Grants:  nudge(12*time.Hour, "car,snowflake"),
		}
		// One proposal: the car loop's context names the forecast, so
		// it cannot exist without it.
		out = append(out, model.Proposal{
			ID: "seed-snow", Kind: "loop-set",
			Title: "Watch the forecast for snow, and ask whether the car is parked for it?",
			Why: "The forecast is a signal: never acted on, only read by the car loop, which is quiet unless some hour of the next day is below 1 °C. " +
				car.Why + " " + needBudget + " " + guess + " " + inShadow,
			Evidence: append(facts(snow), facts(car)...),
			Effect:   []model.Event{set(snow), set(car)},
		})
	}

	out = append(out, floors(cfg)...)

	// ---- code: GitHub, and an agent on demand (code.go) ---------------
	out = append(out, codeProposals(cfg)...)

	// ---- cluster -----------------------------------------------------
	out = append(out, loopProposal("Watch days left on the bank login?", model.Loop{
		ID: "bank-login", Domain: model.Cluster,
		Title: "Bank login",
		Why:   "The bank's consent expires, and finance stops reading transactions until someone logs in again.",
		Unit:  "days",
		Sensor: httpJSON(6*time.Hour, map[string]string{"url": FinanceRead + "/v1/status", "secret": SecretFinance,
			"path": "login_days_left"}),
		Drift:  model.Drift{Kind: model.Hold, StaleAfter: d(2 * day)},
		Band:   band(14, 3, 0.1),
		Grants: nudge(day, "bank"),
	}))
	out = append(out, loopProposal("Watch the fullest disk in the cluster?", model.Loop{
		ID: "disk-headroom", Domain: model.Cluster,
		Title: "Disk headroom",
		Why:   "A full disk stops Longhorn and the nodes in ways that are slow to repair, so the fullest one is the one that matters.",
		Unit:  "% free",
		Sensor: promQL(15*time.Minute,
			`min(100 * node_filesystem_avail_bytes{fstype="xfs"} / node_filesystem_size_bytes{fstype="xfs"})`),
		Drift:  model.Drift{Kind: model.Hold, StaleAfter: d(2 * time.Hour)},
		Band:   band(20, 10, 0.1),
		Grants: nudge(day, "floppy_disk"),
	}))
	out = append(out, loopProposal("Watch the age of the oldest backup?", model.Loop{
		ID: "backup-age", Domain: model.Cluster,
		Title: "Backup age",
		Why:   "A backup that silently stopped is found out on the day it is needed; the nightly job should keep every volume under a day and a bit.",
		Unit:  "hours",
		// The newest backup of each volume in the backup group, and of
		// those the oldest (k8s/apps/monitoring/longhorn-backup-rules.yaml).
		Sensor: promQL(30*time.Minute,
			`max((time() - max by (volume) (longhorn_backupvolume_last_backup_timestamp_seconds)) and on (volume) longhorn_volume_cr_created_timestamp_seconds{backup_group="enabled"}) / 3600`),
		Drift:  model.Drift{Kind: model.Hold, StaleAfter: d(3 * time.Hour)},
		Band:   band(30, 48, 0.1),
		Grants: nudge(day, "package"),
	}))
	out = append(out, loopProposal("Watch how many alerts are firing?", model.Loop{
		ID: "alerts-firing", Domain: model.Cluster,
		Title: "Alerts firing",
		Why:   "An alert nobody looks at is noise; one that has fired for hours deserves a look.",
		Unit:  "alerts",
		// Active, not silenced, not inhibited, and not severity "none"
		// (the always-firing Watchdog).
		Sensor: httpJSON(5*time.Minute, map[string]string{
			"url": Alertmanager + "/api/v2/alerts?" + url.Values{
				"active": {"true"}, "silenced": {"false"}, "inhibited": {"false"},
				"filter": {`severity!="none"`},
			}.Encode(),
			"path": "*", "reduce": "count", "empty": "0"}),
		Drift:  model.Drift{Kind: model.Hold, StaleAfter: d(time.Hour)},
		Band:   band(0, 3, 0),
		Grants: nudge(6*time.Hour, "rotating_light"),
	}))
	out = append(out, selfHealth())
	out = append(out, parentToken())
	return out
}

// loopProposal is the card for one loop that nudges.
func loopProposal(title string, l model.Loop) model.Proposal {
	return model.Proposal{
		ID: "seed-" + string(l.ID), Kind: "loop-set", Loop: l.ID,
		Title:    title,
		Why:      l.Why + " " + needBudget + " " + guess + " " + inShadow,
		Evidence: facts(l),
		Effect:   []model.Event{set(l)},
	}
}

func set(l model.Loop) model.Event {
	return model.Event{Level: model.Purpose, Type: model.EvLoopSet, Loop: l.ID, Payload: model.MustPayload(l)}
}

// facts is what the card shows under the question.
func facts(l model.Loop) []model.Fact {
	name := l.Title + ": "
	out := []model.Fact{{Label: name + "reads", Value: reads(l.Sensor)}}
	if b := l.Band; b != nil {
		good, bad := "≤", "≥"
		if b.Viable < b.Comfort {
			good, bad = "≥", "≤"
		}
		comfort := fmt.Sprintf("%s %s %s", good, num(b.Comfort), l.Unit)
		alarm := fmt.Sprintf("%s %s %s", bad, num(b.Viable), l.Unit)
		if l.Unit == yesNo {
			comfort, alarm = yesNoText(b.Comfort), yesNoText(b.Viable)
		}
		out = append(out,
			model.Fact{Label: name + "comfortable", Value: comfort},
			model.Fact{Label: name + "alarm", Value: alarm})
	} else {
		out = append(out, model.Fact{Label: name + "band", Value: "none: a signal other loops read"})
	}
	for _, r := range l.Context {
		out = append(out, model.Fact{Label: name + "only while", Value: fmt.Sprintf("%s %s %s", r.When.Loop, r.When.Op, num(r.When.Value))})
	}
	for _, g := range l.Grants {
		out = append(out, model.Fact{Label: name + "nudge", Value: fmt.Sprintf("%s, at most once every %s, costs %s attention",
			g.Effector, span(g.Cooldown.D()), num(g.Cost[Attention]))})
	}
	return out
}

func reads(b model.SensorBinding) string {
	every := ""
	if b.Every > 0 {
		every = ", every " + span(b.Every.D())
	}
	switch b.Kind {
	case sensor.SelfReport:
		return "what you report"
	case self.Kind:
		return "its own ledger: " + b.Params["metric"] + every
	case prom.Kind:
		return "Prometheus: " + b.Params["query"] + every
	}
	u := b.Params["url"]
	if p, err := url.Parse(u); err == nil {
		u = p.Host + p.Path
	}
	what := b.Params["path"]
	if m := b.Params["minus"]; m != "" {
		what += " − " + m
	}
	if n := b.Params["tail"]; n != "" {
		what += " (last " + n + ")"
	}
	if r := b.Params["reduce"]; r != "" {
		what = r + " of " + what
	}
	switch sc := b.Params["scale"]; sc {
	case "":
	case perHour:
		what += ", seconds as hours"
	default:
		what += " × " + sc
	}
	return u + " → " + what + every
}

// span says a duration the way a person would: "day", "3 days",
// "12h", "15m".
func span(v time.Duration) string {
	switch {
	case v == day:
		return "day"
	case v > day && v%day == 0:
		return strconv.Itoa(int(v/day)) + " days"
	case v >= time.Hour && v%time.Hour == 0:
		return strconv.Itoa(int(v/time.Hour)) + "h"
	case v%time.Minute == 0:
		return strconv.Itoa(int(v/time.Minute)) + "m"
	}
	return v.String()
}

// yesNo is the unit of a 0/1 variable.
const yesNo = "yes/no"

func yesNoText(v float64) string {
	if v != 0 {
		return "yes"
	}
	return "no"
}

func num(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// Install raises every seed proposal the ledger has not seen, as the
// system (an adapt-level event: it decides nothing). A proposal whose
// loops all exist already — set by hand, or approved under another
// id — is not raised either: approving it would replace them.
func Install(ctx context.Context, store model.Store, cfg Config) (added int, err error) {
	st, err := store.State(ctx)
	if err != nil {
		return 0, fmt.Errorf("seed: %w", err)
	}
	for _, p := range Proposals(cfg) {
		if _, seen := st.Proposals[p.ID]; seen || allLive(st, p) {
			continue
		}
		if _, err := store.Append(ctx, model.Event{
			Type: model.EvProposed, Level: model.Adapt, Loop: p.Loop, Actor: Actor, Payload: model.MustPayload(p),
		}); err != nil {
			return added, fmt.Errorf("seed: propose %s: %w", p.ID, err)
		}
		added++
	}
	return added, nil
}

func allLive(st model.State, p model.Proposal) bool {
	for _, e := range p.Effect {
		if l, ok := st.Loops[e.Loop]; !ok || l.Retired {
			return false
		}
	}
	return len(p.Effect) > 0
}
