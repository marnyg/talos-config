// What the owner can rely on: no write without a person from this
// site; every page draws from the ledger; approving changes Vitals;
// an effect says exactly what it will do.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/model"
)

// writes lists every POST route with a body it would accept.
func writes(f *fixture) []post {
	f.propose(model.Proposal{ID: "p-w", Kind: "diagnose", Title: "Look at disk?"})
	acted, err := f.led.Append(context.Background(), model.Event{Type: model.EvActed, Loop: "dishes", Actor: model.System("engine"),
		Payload: model.MustPayload(model.Acted{Grant: 0, Effector: "notify", Tier: model.Remind, X: 0.5})})
	must(f.t, err)
	act := strconv.FormatInt(acted.Seq, 10)
	spec, _ := json.Marshal(model.Loop{ID: "plants", Domain: model.Household, Title: "Plants", Sensor: selfReport(), Band: band(3, 7)})
	return []post{
		{path: "/decisions/p-w", form: url.Values{"choice": {"approve"}}},
		{path: "/loops", form: url.Values{"spec": {string(spec)}}},
		{path: "/loops/dishes/report", form: url.Values{"value": {"0"}}},
		{path: "/loops/dishes/done"},
		{path: "/loops/dishes/pause", form: url.Values{"on": {"1"}}},
		{path: "/loops/dishes/shadow", form: url.Values{"on": {"1"}}},
		{path: "/loops/dishes/retire"},
		{path: "/values", form: url.Values{"text": {"Quiet evenings."}}},
		{path: "/acts/" + act + "/done"},
		{path: "/acts/" + act + "/snooze"},
	}
}

func TestEveryWriteNeedsAPersonFromThisSite(t *testing.T) {
	f := newFixture(t)
	for _, w := range writes(f) {
		before := f.state().Seq
		lastObs, _, _ := f.led.Last(context.Background(), "dishes")
		cases := []struct {
			name string
			p    post
			want int
		}{
			{"nobody", post{}, http.StatusUnauthorized},
			{"not in the group", post{who: "outsider"}, http.StatusForbidden},
			{"bridge down", post{who: "down"}, http.StatusBadGateway},
			{"cross-site origin", post{who: "phone", origin: "https://evil.example"}, http.StatusForbidden},
			{"null origin", post{who: "phone", origin: "null"}, http.StatusForbidden},
			{"cross-site fetch", post{who: "phone", site: "cross-site"}, http.StatusForbidden},
			{"same-site but another origin", post{who: "phone", site: "same-site"}, http.StatusForbidden},
		}
		for _, c := range cases {
			p := c.p
			p.path, p.form = w.path, w.form
			if rec := f.post(p); rec.Code != c.want {
				t.Errorf("POST %s %s: %d, want %d (%s)", w.path, c.name, rec.Code, c.want, rec.Body.String())
			}
		}
		if got := f.state().Seq; got != before {
			t.Errorf("POST %s: refused requests appended %d events", w.path, got-before)
		}
		if o, _, _ := f.led.Last(context.Background(), "dishes"); o != lastObs {
			t.Errorf("POST %s: a refused request stored a reading", w.path)
		}
	}
}

func TestWritesFromThisSiteSucceed(t *testing.T) {
	f := newFixture(t)
	ws := writes(f)
	// Retire last among the dishes writes, and acts before it (its loop goes).
	order := []int{0, 1, 2, 3, 4, 5, 7, 8, 9, 6}
	for _, i := range order {
		w := ws[i]
		w.who, w.origin, w.site = "phone", "http://homeostat.gw.mesh.internal", "same-origin"
		rec := f.post(w)
		if rec.Code != http.StatusOK && rec.Code != http.StatusSeeOther {
			t.Errorf("POST %s: %d %s", w.path, rec.Code, rec.Body.String())
		}
	}
	st := f.state()
	if !st.Loops["dishes"].Retired || st.Proposals["p-w"].Status != "approved" || st.Loops["plants"].ID == "" {
		t.Fatalf("writes did not land: dishes %+v, p-w %s", st.Loops["dishes"], st.Proposals["p-w"].Status)
	}
	evs, err := f.led.Events(context.Background(), model.EventFilter{Level: model.Purpose, AfterSeq: 1})
	must(t, err)
	for _, ev := range evs[len(evs)-3:] {
		if ev.Actor.Kind != "human" || ev.Actor.Name == "" {
			t.Errorf("event %d %s attributed to %+v", ev.Seq, ev.Type, ev.Actor)
		}
	}
}

func TestActButtonsAnswerShortText(t *testing.T) {
	f := newFixture(t)
	acted, err := f.led.Append(context.Background(), model.Event{Type: model.EvActed, Loop: "dishes", Actor: model.System("engine"),
		Payload: model.MustPayload(model.Acted{Effector: "notify", Tier: model.Remind, X: 0.5})})
	must(t, err)
	path := "/acts/" + strconv.FormatInt(acted.Seq, 10) + "/done"
	rec := f.post(post{path: path, who: "phone"}) // no Origin, no Sec-Fetch-Site: the ntfy app
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), "Done: act") || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("done: %d %q", rec.Code, rec.Body.String())
	}
	evs, _ := f.led.Events(context.Background(), model.EventFilter{Types: []string{model.EvOutcome}})
	if len(evs) != 1 || evs[0].Actor.Kind != "human" || evs[0].Actor.Name != "phone" {
		t.Fatalf("outcome events: %+v", evs)
	}
	if o, _, _ := f.led.Last(context.Background(), "dishes"); o.Value != 0 || !o.Reset {
		t.Fatalf("done on a self-report loop is a reading at 0: %+v", o)
	}
	if rec := f.post(post{path: "/acts/99999/snooze", who: "phone"}); rec.Code != http.StatusNotFound {
		t.Fatalf("snooze of no act: %d %q", rec.Code, rec.Body.String())
	}
}

func TestVitalsTellsEveryStateApart(t *testing.T) {
	f := newFixture(t)
	code, body := f.get("/")
	if code != http.StatusOK {
		t.Fatalf("GET /: %d\n%s", code, body)
	}
	row := func(id string) string {
		i := strings.Index(body, `id="loop-`+id+`"`)
		if i < 0 {
			t.Fatalf("no row for %s", id)
		}
		j := strings.Index(body[i:], "</article>")
		return body[strings.LastIndex(body[:i], "<article"):][:j+len("</article>")+i-strings.LastIndex(body[:i], "<article")]
	}
	cases := []struct {
		id    string
		class string
		words []string
	}{
		{"laundry", "st-in", []string{">in band<", "2 days", "comfort ≤ 7, breach ≥ 14 days", "Done now"}},
		{"dishes", "st-out", []string{">out<", "remind via notify"}},
		{"disk", "st-breach", []string{">breach<", "97 %"}},
		{"haircut", "shadow", []string{">shadow<", "shadow: would remind via notify"}},
		{"floors", "paused", []string{">paused<"}},
		{"car", "dormant", []string{"dormant: no activate rule holds"}},
		{"snow", "st-signal", []string{">signal<", "observed, never acted on"}},
		{"backup", "failing", []string{"sensor failing"}},
		{"bank", "st-unknown", []string{"never observed"}},
	}
	for _, c := range cases {
		r := row(c.id)
		cls := regexp.MustCompile(`class="([^"]*)"`).FindStringSubmatch(r)[1]
		if !strings.Contains(" "+cls+" ", " "+c.class+" ") {
			t.Errorf("%s: classes %q, want %q", c.id, cls, c.class)
		}
		for _, w := range c.words {
			if !strings.Contains(r, w) {
				t.Errorf("%s: row lacks %q:\n%s", c.id, w, r)
			}
		}
	}
	if b, h := strings.Index(body, "Budgets"), strings.Index(body, ">household<"); b < 0 || h < 0 || b > h {
		t.Errorf("budgets (%d) must come before the domains (%d)", b, h)
	}
	// snow is a signal left in shadow: with no grant, shadow means
	// nothing, so no badge.
	if r := row("snow"); strings.Contains(r, ">shadow<") {
		t.Errorf("a loop with no grant shows a shadow badge:\n%s", r)
	}
	if !strings.Contains(row("tokens"), "Token spend") {
		t.Error("the budget loop is not shown")
	}
}

func TestApprovingChangesWhatVitalsShows(t *testing.T) {
	f := newFixture(t)
	f.propose(model.Proposal{ID: "p1", Kind: "shadow-off", Title: "Let haircut act?", Loop: "haircut", Effect: []model.Event{
		{Type: model.EvLoopShadow, Loop: "haircut", Payload: model.MustPayload(model.Flag{On: false})},
	}})
	_, before := f.get("/")
	if !strings.Contains(before, "<strong>1</strong> open decision waiting") {
		t.Fatalf("Vitals does not count the open decision")
	}
	if !strings.Contains(before, "shadow: would remind via notify") {
		t.Fatalf("haircut not shown in shadow before approval")
	}
	rec := f.post(post{path: "/decisions/p1", form: url.Values{"choice": {"approve"}, "note": {"fine"}}, who: "phone", htmx: true})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "approved</strong> by phone (person)") || !strings.Contains(rec.Body.String(), "fine") {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body.String())
	}
	_, after := f.get("/")
	if strings.Contains(after, "open decision waiting") {
		t.Errorf("Vitals still counts an open decision")
	}
	if strings.Contains(after, "shadow: would remind") {
		t.Errorf("haircut still shown in shadow after approval")
	}
	if !strings.Contains(after, "remind via notify") {
		t.Errorf("haircut's next act is not shown live")
	}
	// Decided cards say who and when.
	_, dec := f.get("/decisions")
	if !strings.Contains(dec, "approved</strong> by phone (person)") {
		t.Errorf("decisions page lacks the answer")
	}
	// A second answer is refused in plain words.
	rec = f.post(post{path: "/decisions/p1", form: url.Values{"choice": {"reject"}}, who: "phone", htmx: true})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "approved") {
		t.Errorf("second answer: %d %q", rec.Code, rec.Body.String())
	}
}

func TestExpiredQuestionIsSaidPlainly(t *testing.T) {
	f := newFixture(t)
	f.propose(model.Proposal{ID: "p2", Kind: "act-once", Title: "Remind about dishes?", Loop: "dishes"})
	_, err := f.led.Append(context.Background(), model.Event{Type: model.EvProposalExpired, Loop: "dishes", Actor: model.System("engine"), Payload: model.MustPayload(model.Ref{ID: "p2"})})
	must(t, err)
	rec := f.post(post{path: "/decisions/p2", form: url.Values{"choice": {"approve"}}, who: "phone", htmx: true})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "This question has expired") {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
}

func TestPagesRender(t *testing.T) {
	f := newFixture(t)
	f.propose(model.Proposal{ID: "p3", Kind: "loop-set", Title: "Wash more often?", Why: "It keeps breaching.", Loop: "laundry",
		Evidence: []model.Fact{{Label: "breaches", Value: "3"}},
		Effect:   []model.Event{{Type: model.EvLoopSet, Loop: "laundry", Payload: model.MustPayload(withComfort(f.state().Loops["laundry"], 9))}}})
	_, err := f.led.Append(context.Background(), model.Event{Type: model.EvActed, Loop: "haircut", Actor: model.System("engine"),
		Payload: model.MustPayload(model.Acted{Effector: "notify", Tier: model.Remind, Shadow: true, X: 0.6, Text: "Haircut is due"})})
	must(t, err)
	pages := []struct {
		path string
		want []string
	}{
		{"/decisions", []string{"Wash more often?", "It keeps breaching.", "breaches", "set loop <code>laundry</code>: comfort 7 → 9 days", "raw event", `value="approve"`, `value="defer"`}},
		{"/decisions/p3/card", []string{`id="p-p3"`, "If you approve"}},
		{"/loops/laundry", []string{"Why it exists", "Clean clothes.", "self-report", "z-comfort", "z-breach", "remind", "Report a reading", "Put in shadow", "Retire"}},
		{"/loops/disk", []string{"<code>prom-token</code> (by name) — mounted", "97 %", "prometheus"}},
		{"/loops/backup", []string{"failing", "connection refused"}},
		{"/loops/haircut", []string{"What it would have done", "would have reminded via notify", "Haircut is due", "Take out of shadow"}},
		{"/loops/bank", []string{"never"}},
		{"/loops/snow", []string{"Snow forecast", "Pause"}},
		{"/integrity", []string{"prom-token", "disk (sensor)", "openrouter", "used by no loop", "remind", "self-report", "Sleep before chores.", "0.0012", "deepseek/x", "ledger.jsonl", "laptop (person)", "system: engine"}},
		{"/integrity?actor=human", []string{"laptop (person)"}},
		{"/integrity?at=1", []string{"As of event 1", "created since"}},
		{"/integrity?at=2026-12-14", []string{"As of event 0"}},
		{"/loops", []string{"Write a loop by hand", "self-report"}},
		{"/loops?from=laundry", []string{"&#34;laundry&#34;", "Clean clothes."}},
	}
	for _, p := range pages {
		code, body := f.get(p.path)
		if code != http.StatusOK {
			t.Errorf("GET %s: %d\n%s", p.path, code, body)
			continue
		}
		for _, w := range p.want {
			if !strings.Contains(body, w) {
				t.Errorf("GET %s lacks %q", p.path, w)
			}
		}
	}
	// A loop with no grant has no shadow control: shadow means nothing there.
	if _, body := f.get("/loops/snow"); strings.Contains(body, "out of shadow") || strings.Contains(body, "Put in shadow") || strings.Contains(body, ">shadow<") {
		t.Errorf("/loops/snow offers shadow on a loop that cannot act")
	}
	if code, _ := f.get("/loops/nope"); code != http.StatusNotFound {
		t.Errorf("unknown loop: %d", code)
	}
	if code, _ := f.get("/decisions/nope/card"); code != http.StatusNotFound {
		t.Errorf("unknown card: %d", code)
	}
	if _, body := f.get("/integrity?actor=human"); strings.Contains(body, "system: engine") {
		t.Errorf("actor filter let a system event through")
	}
	code, body := f.get("/integrity/ledger.jsonl")
	if lines := strings.Count(body, "\n"); code != http.StatusOK || int64(lines) != f.state().Seq {
		t.Errorf("export: %d, %d lines for %d events", code, lines, f.state().Seq)
	}
	if code, _ := f.get("/static/app.js"); code != http.StatusOK {
		t.Errorf("static asset: %d", code)
	}
}

func withComfort(l model.Loop, c float64) model.Loop {
	b := *l.Band
	b.Comfort = c
	l.Band = &b
	return l
}

func TestLedgerPages(t *testing.T) {
	f := newFixture(t)
	for i := range 60 {
		_, err := f.led.Append(context.Background(), model.Event{Type: model.EvMetered, Actor: model.Model("m"),
			Payload: model.MustPayload(model.Metered{Model: "m", Role: "simple", USD: float64(i) / 1000})})
		must(t, err)
	}
	_, first := f.get("/integrity?actor=model")
	m := regexp.MustCompile(`before=(\d+)#ledger`).FindStringSubmatch(first)
	if m == nil {
		t.Fatal("no link to the older page")
	}
	_, older := f.get("/integrity?actor=model&before=" + m[1])
	if n := strings.Count(older, `class="ev `); n != 10 {
		t.Errorf("older page has %d events, want 10", n)
	}
}

func TestSpecFormSaysWhatIsWrong(t *testing.T) {
	f := newFixture(t)
	cases := []struct {
		spec string
		want string
	}{
		{`{"id": "x",`, "The spec ends early"},
		{`{"id": "x"}}`, "after the spec"},
		{`{"id": x}`, "Not valid JSON near line 1"},
		{`{"id": "x", "domian": "household"}`, `unknown field &#34;domian&#34;`},
		{`{"id": "x", "domain": "household", "title": "X", "sensor": {"kind": "telepathy"}}`, `Sensor kind &#34;telepathy&#34; is not built in`},
		{`{"id": "x", "domain": "household", "title": "X", "sensor": {"kind": "prometheus", "params": {"secret": "bank-pin"}}}`, "is not mounted"},
		{`{"id": "x", "domain": "garden", "title": "X", "sensor": {"kind": "self-report"}}`, "want household, cluster, code or self"},
		{`{"id": "x", "domain": "household", "title": "X", "sensor": {"kind": "self-report"}, "band": {"comfort": 1, "viable": 2}, "grants": [{"effector": "fax", "tier": "remind"}]}`, `effector &#34;fax&#34; is not built in`},
	}
	for _, c := range cases {
		rec := f.post(post{path: "/loops", form: url.Values{"spec": {c.spec}}, who: "phone"})
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("spec %s: %d, want 422 with %q\n%s", c.spec, rec.Code, c.want, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "Not saved") {
			t.Errorf("spec %s: the page does not say it was not saved", c.spec)
		}
	}
	rec := f.post(post{path: "/loops", form: url.Values{"spec": {specSkeleton}}, who: "phone"})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/loops/laundry" {
		t.Fatalf("good spec: %d %s", rec.Code, rec.Body.String())
	}
}

func TestShadowOffNeedsAWorkingSensor(t *testing.T) {
	f := newFixture(t)
	// bank: never observed.
	_, err := f.led.Decree(context.Background(), authz.ForTest(t, "laptop"), model.Event{Type: model.EvLoopShadow, Loop: "bank", Payload: model.MustPayload(model.Flag{On: true})})
	must(t, err)
	rec := f.post(post{path: "/loops/bank/shadow", form: url.Values{"on": {"0"}}, who: "phone", htmx: true})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "never been observed") {
		t.Errorf("never observed: %d %q", rec.Code, rec.Body.String())
	}
	_, err = f.led.Decree(context.Background(), authz.ForTest(t, "laptop"), model.Event{Type: model.EvLoopShadow, Loop: "backup", Payload: model.MustPayload(model.Flag{On: true})})
	must(t, err)
	rec = f.post(post{path: "/loops/backup/shadow", form: url.Values{"on": {"0"}}, who: "phone", htmx: true})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "sensor is failing") {
		t.Errorf("failing: %d %q", rec.Code, rec.Body.String())
	}
	if !f.state().Loops["backup"].Shadow || !f.state().Loops["bank"].Shadow {
		t.Error("a refused shadow-off changed the loop")
	}
	// haircut is observed and healthy: it may go live, and the row comes back.
	rec = f.post(post{path: "/loops/haircut/shadow", form: url.Values{"on": {"0"}}, who: "phone", htmx: true})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="loop-haircut"`) || strings.Contains(rec.Body.String(), ">shadow<") {
		t.Errorf("haircut live: %d %s", rec.Code, rec.Body.String())
	}
}

func TestApprovalCannotTakeABlindLoopLive(t *testing.T) {
	f := newFixture(t)
	_, err := f.led.Decree(context.Background(), authz.ForTest(t, "laptop"), model.Event{Type: model.EvLoopShadow, Loop: "bank", Payload: model.MustPayload(model.Flag{On: true})})
	must(t, err)
	f.propose(model.Proposal{ID: "p4", Kind: "shadow-off", Title: "Let bank act?", Loop: "bank", Effect: []model.Event{
		{Type: model.EvLoopShadow, Loop: "bank", Payload: model.MustPayload(model.Flag{On: false})},
	}})
	rec := f.post(post{path: "/decisions/p4", form: url.Values{"choice": {"approve"}}, who: "phone", htmx: true})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "never been observed") {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
	if st := f.state(); !st.Loops["bank"].Shadow || st.Proposals["p4"].Status != "open" {
		t.Fatal("a refused approval changed the state")
	}
	if rec := f.post(post{path: "/decisions/p4", form: url.Values{"choice": {"reject"}}, who: "phone", htmx: true}); rec.Code != http.StatusOK {
		t.Fatalf("reject: %d", rec.Code)
	}
}

func TestReportAndDone(t *testing.T) {
	f := newFixture(t)
	if rec := f.post(post{path: "/loops/dishes/report", form: url.Values{"value": {"0,5"}}, who: "phone"}); rec.Code != http.StatusSeeOther {
		t.Fatalf("report: %d %s", rec.Code, rec.Body.String())
	}
	if o, _, _ := f.led.Last(context.Background(), "dishes"); o.Value != 0.5 || o.By != "phone" {
		t.Fatalf("reading: %+v", o)
	}
	if rec := f.post(post{path: "/loops/dishes/report", form: url.Values{"value": {"lots"}}, who: "phone", htmx: true}); rec.Code != http.StatusBadRequest {
		t.Fatalf("not a number: %d", rec.Code)
	}
	if rec := f.post(post{path: "/loops/disk/report", form: url.Values{"value": {"1"}}, who: "phone", htmx: true}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "not self-report") {
		t.Fatalf("report on a polled loop: %d %q", rec.Code, rec.Body.String())
	}
	f.now = f.now.Add(time.Minute)
	rec := f.post(post{path: "/loops/laundry/done", who: "phone", htmx: true, form: url.Values{"back": {"/"}}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="loop-laundry"`) || !strings.Contains(rec.Body.String(), "0 days") {
		t.Fatalf("done: %d %s", rec.Code, rec.Body.String())
	}
}

func TestValues(t *testing.T) {
	f := newFixture(t)
	rec := f.post(post{path: "/values", form: url.Values{"text": {"Weekends are free."}}, who: "phone", htmx: true})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Weekends are free.") {
		t.Fatalf("state: %d %s", rec.Code, rec.Body.String())
	}
	vs := f.state().Values
	rec = f.post(post{path: "/values", form: url.Values{"withdraw": {strconv.FormatInt(vs[0].Seq, 10)}}, who: "phone"})
	if rec.Code != http.StatusSeeOther || len(f.state().Values) != 1 {
		t.Fatalf("withdraw: %d, values %v", rec.Code, f.state().Values)
	}
	if rec := f.post(post{path: "/values", form: url.Values{"text": {"  "}}, who: "phone", htmx: true}); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty value: %d", rec.Code)
	}
}

func TestEffectWordsForEveryPurposeEvent(t *testing.T) {
	f := newFixture(t)
	st := f.state()
	laundry := st.Loops["laundry"]
	promoted := laundry
	promoted.Grants = []model.Grant{{Effector: "notify", Tier: model.ActSilent, Cooldown: laundry.Grants[0].Cooldown}}
	twoChanges := withComfort(laundry, 9)
	twoChanges.Title = "Washing"
	newLoop := model.Loop{ID: "plants", Domain: model.Household, Title: "Plants", Why: "Alive plants.", Sensor: model.SensorBinding{Kind: "prometheus", Params: map[string]string{"secret": "prom-token"}}, Band: band(3, 7), Grants: remind}
	f.propose(model.Proposal{ID: "pv", Title: "q"})
	ev := func(typ string, loop model.LoopID, payload any) model.Event {
		e := model.Event{Type: typ, Loop: loop}
		if payload != nil {
			e.Payload = model.MustPayload(payload)
		}
		return e
	}
	st = f.state()
	cases := []struct {
		name  string
		ev    model.Event
		words string
		lines []string
	}{
		{"loop.set one field", ev(model.EvLoopSet, "laundry", withComfort(laundry, 9)), "set loop <code>laundry</code>: comfort 7 → 9 days", nil},
		{"loop.set tier", ev(model.EvLoopSet, "laundry", promoted), "set loop <code>laundry</code>: grant 1 (notify) tier remind → act silently", nil},
		{"loop.set diff", ev(model.EvLoopSet, "laundry", twoChanges), "set loop <code>laundry</code>: 2 changes", []string{"comfort 7 → 9 days", "title Laundry → Washing"}},
		{"loop.set new", ev(model.EvLoopSet, "plants", newLoop), "create loop <code>plants</code> — Plants (household)", []string{"why: Alive plants.", "secret <code>prom-token</code>", "band: comfort ≤ 3, breach ≥ 7", "grant 1: notify — remind, at most once per 1d", "starts in shadow"}},
		{"shadow off", ev(model.EvLoopShadow, "haircut", model.Flag{On: false}), "take <code>haircut</code> out of shadow: it starts acting on its grants", []string{"grant 1: notify — remind"}},
		{"shadow on", ev(model.EvLoopShadow, "laundry", model.Flag{On: true}), "put <code>laundry</code> in shadow", nil},
		{"pause", ev(model.EvLoopPaused, "laundry", model.Flag{On: true}), "pause <code>laundry</code>", nil},
		{"resume", ev(model.EvLoopPaused, "floors", model.Flag{On: false}), "resume <code>floors</code>", nil},
		{"retire", ev(model.EvLoopRetired, "laundry", nil), "retire <code>laundry</code> — Laundry: it is no longer read or acted on", nil},
		{"value stated", ev(model.EvValueStated, "", model.Text{Text: "Rest <first>"}), "state the value “Rest &lt;first&gt;”", nil},
		{"value withdrawn", ev(model.EvValueWithdrawn, "", model.Ref{Seq: st.Values[0].Seq}), "withdraw the value “Sleep before chores.”", nil},
		{"decided", ev(model.EvDecided, "", model.Decided{Proposal: "pv", Choice: "approve"}), "answer “q”: approve", nil},
		{"act once", ev(model.EvActOnce, "dishes", model.ActOnce{Grant: 0}), "act once on <code>dishes</code> with notify (grant 1)", []string{"for this excursion only"}},
		{"agent once", ev(model.EvAgentOnce, "", model.AgentOnce{Prompt: "Fix <main>.", Repo: "marnyg/talos-config", Ref: "main", Title: "Fix main"}),
			"open an agent session on <code>marnyg/talos-config</code> at <code>main</code>: Fix main", []string{"<pre>Fix &lt;main&gt;.</pre>"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := effectOf(c.ev, st)
			if !strings.HasPrefix(string(e.Words), c.words) {
				t.Errorf("words:\n got %s\nwant %s", e.Words, c.words)
			}
			all := ""
			for _, l := range e.Lines {
				all += string(l) + "\n"
			}
			for _, l := range c.lines {
				if !strings.Contains(all, l) {
					t.Errorf("lines lack %q:\n%s", l, all)
				}
			}
			if !strings.Contains(e.Raw, `"type": "`+c.ev.Type+`"`) {
				t.Errorf("raw lacks the type: %s", e.Raw)
			}
		})
	}
	// Every purpose type is covered.
	seen := map[string]bool{}
	for _, c := range cases {
		seen[c.ev.Type] = true
	}
	for _, typ := range []string{model.EvLoopSet, model.EvLoopShadow, model.EvLoopPaused, model.EvLoopRetired, model.EvValueStated, model.EvValueWithdrawn, model.EvDecided, model.EvActOnce, model.EvAgentOnce} {
		if !seen[typ] {
			t.Errorf("no case for %s", typ)
		}
	}
}

func TestSVGHasTheBandZones(t *testing.T) {
	b := band(7, 14)
	for name, svg := range map[string]string{
		"bar":   string(bandBar(b, true, 0.4, 1, "out")),
		"chart": string(chart([]model.Observation{{At: t0.Add(-48 * time.Hour), Value: 0}, {At: t0.Add(-time.Hour), Value: 9}}, model.Drift{Kind: model.Linear, Rate: 1}, b, "days", t0)),
		"below": string(chart([]model.Observation{{At: t0.Add(-time.Hour), Value: 5}}, model.Drift{}, band(7, 2), "", t0)),
	} {
		for _, z := range []string{`class="z-comfort"`, `class="z-tol"`, `class="z-breach"`} {
			if !strings.Contains(svg, z) {
				t.Errorf("%s lacks %s:\n%s", name, z, svg)
			}
		}
	}
	if s := string(bandBar(b, true, 0.4, 0.3, "out")); !strings.Contains(s, "marker hollow") {
		t.Errorf("an unsure estimate must be drawn hollow: %s", s)
	}
	if s := string(bandBar(b, true, 0.4, 0.9, "out")); strings.Contains(s, "hollow") {
		t.Errorf("a sure estimate is drawn hollow: %s", s)
	}
	if s := string(bandBar(b, false, 0, 0, "never observed")); strings.Contains(s, "marker") {
		t.Errorf("an unobserved loop has no marker: %s", s)
	}
	// A linear loop's line rises between readings; it does not fall from 0 to 9.
	path := estimatePath([]model.Observation{{At: t0.Add(-48 * time.Hour), Value: 0}}, model.Drift{Kind: model.Linear, Rate: 1}, t0)
	if len(path) != 2 || path[1].v != 2 {
		t.Errorf("linear path: %+v", path)
	}
}

// The only non-test place a Human is made is authz.Bridge: nothing in
// homeostat calls authz.ForTest outside a _test.go file.
func TestForTestIsOnlyInTests(t *testing.T) {
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "authz.ForTest") {
			t.Errorf("%s calls authz.ForTest outside a test", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSameOrigin(t *testing.T) {
	cases := []struct {
		origin, site string
		ok           bool
	}{
		{"", "", true},
		{"http://homeostat.gw.mesh.internal", "same-origin", true},
		{"https://homeostat.gw.mesh.internal", "", true},
		{"", "none", true},
		{"https://homeostat.gw.mesh.internal.evil.example", "", false},
		{"https://evil.example", "", false},
		{"null", "", false},
		{"", "cross-site", false},
		{"", "same-site", false},
	}
	for _, c := range cases {
		r, _ := http.NewRequest(http.MethodPost, "http://homeostat.gw.mesh.internal/values", nil)
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		if got := sameOrigin(r); got != c.ok {
			t.Errorf("origin %q site %q: %v, want %v", c.origin, c.site, got, c.ok)
		}
	}
}

func TestRefusalsAreSentences(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{fmt.Errorf("ledger: decide: proposal %q is expired: %w", "p", model.ErrNotDecidable), "This question has expired: the loop is back in its band"},
		{fmt.Errorf("ledger: decided: proposal %q is approved: %w", "p", model.ErrNotDecidable), "already answered: it was approved"},
		{fmt.Errorf("ledger: decide: no proposal %q", "p"), "There is no such question"},
		{errors.New(`ledger: loop haircut: grants[0] costs "attention", which is not a budget loop`), "spends the attention budget, which is not set yet. Approve the budgets first"},
		{fmt.Errorf("ledger: laundry is %w", model.ErrInBand), "laundry is back in its band; nothing to do."},
	}
	for _, c := range cases {
		got := plain(c.err)
		if !strings.Contains(got, c.want) || strings.Contains(got, "ledger:") || strings.Contains(got, `"p"`) {
			t.Errorf("plain(%v) = %q, want it to say %q", c.err, got, c.want)
		}
	}
}
