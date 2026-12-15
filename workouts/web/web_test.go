package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/marnyg/talos-config/workouts/store"
	"github.com/marnyg/talos-config/workouts/strongimport"
)

func newApp(t *testing.T) (*httptest.Server, *store.Store) {
	t.Helper()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	media := t.TempDir()
	if _, err := strongimport.Import(context.Background(), s, "../strongimport/testdata/export", strongimport.Options{MediaDir: media}); err != nil {
		t.Fatal(err)
	}
	h, err := New(s, media, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(func() { srv.Close(); s.Close() })
	return srv, s
}

func get(t *testing.T, c *http.Client, url string, want ...string) string {
	t.Helper()
	res, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		t.Fatalf("GET %s: %d %s", url, res.StatusCode, b)
	}
	for _, w := range want {
		if !strings.Contains(string(b), w) {
			t.Fatalf("GET %s: missing %q in\n%s", url, w, b)
		}
	}
	return string(b)
}

func post(t *testing.T, c *http.Client, url, form string) *http.Response {
	t.Helper()
	res, err := c.Post(url, "application/x-www-form-urlencoded", strings.NewReader(form))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res
}

func TestPagesAndLiveWorkout(t *testing.T) {
	srv, s := newApp(t)
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	u := srv.URL

	get(t, c, u+"/", "START AN EMPTY WORKOUT", "My Templates", "Upper", "2 × Bench Press")
	get(t, c, u+"/history", "Upper", "Afternoon Workout", "60 kg × 8", "PRs")
	get(t, c, u+"/workouts/w1", "PERFORM AGAIN", "felt heavy", "5 km")
	get(t, c, u+"/exercises", "Bench Press (Barbell)", "My Curl")
	get(t, c, u+"/exercises?q=curl&body=arms", "My Curl")
	get(t, c, u+"/exercises/bench", "Step one", "VIDaaa.mp4")
	get(t, c, u+"/exercises/bench?s=history", "Sets performed", "60 kg × 8")
	get(t, c, u+"/exercises/bench?s=records", "Estimated 1RM", "74 kg", "(×8)")
	get(t, c, u+"/exercises/bench?s=charts", "<svg", "est. 1RM")
	get(t, c, u+"/exercises/new", "Create")
	get(t, c, u+"/templates/t1", "START WORKOUT", "Pull Up")
	get(t, c, u+"/templates/t1/edit", "tpl-editor", "window.TEMPLATE")
	get(t, c, u+"/templates/new/edit", "tpl-editor")
	get(t, c, u+"/measure", "Weight", "Body fat")
	get(t, c, u+"/measure/weight_kg", "History")
	get(t, c, u+"/profile", "Workouts per week", "2</strong> workouts")
	get(t, c, u+"/manifest.webmanifest", "Workouts")
	get(t, c, u+"/sw.js", "caches")
	get(t, c, u+"/static/app.css", "--accent")
	get(t, c, u+"/media/VIDaaa.mp4", "mp4")

	// start from template → log page prefilled
	if res := post(t, c, u+"/workouts/start", "template=t1"); res.StatusCode != 303 || res.Header.Get("Location") != "/log" {
		t.Fatalf("start: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	body := get(t, c, u+"/log", "FINISH", "Bench Press (Barbell)", `value="60"`, "60 kg × 8", "-KG")
	get(t, c, u+"/", "in progress")
	if res := post(t, c, u+"/workouts/start", ""); res.StatusCode != 303 || !strings.Contains(res.Header.Get("Location"), "already") {
		t.Fatalf("second start: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	// pick the first set id from the page and complete it via the API
	i := strings.Index(body, `class="set`)
	j := strings.Index(body[i:], `data-id="`) + i + len(`data-id="`)
	setID := body[j : j+strings.Index(body[j:], `"`)]
	w := 62.5
	reps := 9
	req, _ := http.NewRequest("POST", u+"/api/sets/"+setID, strings.NewReader(`{"kind":"normal","weight":62.5,"reps":9,"completed":true}`))
	req.Header.Set("Content-Type", "application/json")
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var out setJSON
	json.NewDecoder(res.Body).Decode(&out)
	res.Body.Close()
	if !out.Completed || *out.Weight != w || *out.Reps != reps || int(out.Est1RM+0.5) != 80 {
		t.Fatalf("api set: %+v", out)
	}
	// add exercise via picker, add a set to it, then finish updating the template
	get(t, c, u+"/log/add?q=curl", "My Curl")
	post(t, c, u+"/log/add", "exercise=custom1")
	body = get(t, c, u+"/log", "My Curl")
	k := strings.LastIndex(body, `class="slot" data-id="`) + len(`class="slot" data-id="`)
	slotID := body[k : k+strings.Index(body[k:], `"`)]
	req, _ = http.NewRequest("POST", u+"/api/exercise-slots/"+slotID+"/sets", nil)
	if res, err := c.Do(req); err != nil || res.StatusCode != 200 {
		t.Fatalf("add set: %v %v", err, res)
	}
	// superset: the slot update carries it and /log renders data-superset
	req, _ = http.NewRequest("POST", u+"/api/exercise-slots/"+slotID, strings.NewReader(`{"note":"","rest":null,"superset":1}`))
	req.Header.Set("Content-Type", "application/json")
	if res, err := c.Do(req); err != nil || res.StatusCode != 200 {
		t.Fatalf("slot update: %v %v", err, res)
	}
	get(t, c, u+"/log", `class="slot ss" data-id="`+slotID+`" data-rest="" data-superset="1"`, `>SS1</span>`, "Remove from superset", "Superset with…", "Generate warm-up")
	// partial update: a body without "superset" leaves the group alone
	req, _ = http.NewRequest("POST", u+"/api/exercise-slots/"+slotID, strings.NewReader(`{"rest":90}`))
	req.Header.Set("Content-Type", "application/json")
	if res, err := c.Do(req); err != nil || res.StatusCode != 200 {
		t.Fatalf("slot partial update: %v %v", err, res)
	}
	get(t, c, u+"/log", `data-id="`+slotID+`" data-rest="90" data-superset="1"`)
	// warm-ups: the client-generated ramp lands in front of the bench working set
	benchSlot := body[strings.Index(body, `class="slot" data-id="`)+len(`class="slot" data-id="`):]
	benchSlot = benchSlot[:strings.Index(benchSlot, `"`)]
	req, _ = http.NewRequest("POST", u+"/api/exercise-slots/"+benchSlot+"/warmups", strings.NewReader(`[{"kind":"normal","weight":20,"reps":10}]`))
	req.Header.Set("Content-Type", "application/json")
	if res, err := c.Do(req); err != nil || res.StatusCode != 400 {
		t.Fatalf("warmups with kind normal accepted: %v %v", err, res)
	}
	req, _ = http.NewRequest("POST", u+"/api/exercise-slots/"+benchSlot+"/warmups", strings.NewReader(`[{"kind":"warmup","weight":20,"reps":10},{"kind":"warmup","weight":40,"reps":5}]`))
	req.Header.Set("Content-Type", "application/json")
	res, err = c.Do(req)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("warmups: %v %v", err, res)
	}
	var wu []setJSON
	json.NewDecoder(res.Body).Decode(&wu)
	res.Body.Close()
	if len(wu) != 2 || wu[0].ID == "" || wu[0].Position != 0 || wu[1].Position != 1 || wu[1].Kind != "warmup" || *wu[1].Weight != 40 || *wu[1].Reps != 5 {
		t.Fatalf("warmups: %+v", wu)
	}
	body = get(t, c, u+"/log", `kind-warmup" data-id="`+wu[0].ID+`"`, `kind-warmup" data-id="`+wu[1].ID+`"`, `value="40"`)
	if strings.Index(body, wu[1].ID) > strings.Index(body, setID) {
		t.Fatal("warm-up rows rendered after the working set")
	}
	res = post(t, c, u+"/log/finish", "update_template=1")
	if res.StatusCode != 303 || !strings.HasPrefix(res.Header.Get("Location"), "/workouts/") {
		t.Fatalf("finish: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	get(t, c, u+res.Header.Get("Location"), "62.5 kg × 9", "1 PRs")
	tpl, _ := s.GetTemplate(context.Background(), "t1")
	if len(tpl.Exercises) != 1 || len(tpl.Exercises[0].Sets) != 1 || *tpl.Exercises[0].Sets[0].WeightKg != 62.5 {
		t.Fatalf("template not updated from workout: %+v", tpl.Exercises)
	}
	if n, _ := s.CountWorkouts(context.Background()); n != 3 {
		t.Fatalf("workouts %d", n)
	}

	// metrics + settings
	post(t, c, u+"/measure/weight_kg", "value=81,5&date=2026-10-16")
	get(t, c, u+"/measure", "81.5 kg")
	post(t, c, u+"/settings", "rest_s=90&weight_unit=kg")
	get(t, c, u+"/profile", `value="90"`)

	// new exercise + template save JSON
	res = post(t, c, u+"/exercises", "name=Cable+Fly&body=chest&cat=machine_other&instructions=a%0Ab")
	get(t, c, u+res.Header.Get("Location"), "Cable Fly", "Machine other")
	req, _ = http.NewRequest("POST", u+"/templates/new", strings.NewReader(`{"name":"Legs","folder":"u1-my-templates","exercises":[{"exercise":"bench","rest":90,"sets":[{"kind":"warmup","weight":40,"reps":10},{"kind":"normal","weight":80,"reps":5}]}]}`))
	res, _ = c.Do(req)
	var tr map[string]string
	json.NewDecoder(res.Body).Decode(&tr)
	get(t, c, u+tr["redirect"], "Legs", "2 × Bench Press")
	get(t, c, u+"/", "Legs")
}

// TestWeightUnitLb flips weight_unit to lb and checks /log, history and
// the exercise page render converted values while storage stays kg.
func TestWeightUnitLb(t *testing.T) {
	srv, s := newApp(t)
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	u := srv.URL

	post(t, c, u+"/settings", "weight_unit=lb")
	post(t, c, u+"/workouts/start", "template=t1")
	get(t, c, u+"/log", "<th>LB</th>", `value="132.3"`, `data-kg="60"`, "132.3 lb × 8", `data-unit="lb"`, `step="2.5"`, `id="plate-dialog"`, "44.1 lb")
	get(t, c, u+"/history", " lb")
	get(t, c, u+"/exercises/bench?s=records", "164 lb", "132.3 lb (×8)")
	post(t, c, u+"/log/cancel", "")

	// stored value is still kg
	tpl, _ := s.GetTemplate(context.Background(), "t1")
	if *tpl.Exercises[0].Sets[0].WeightKg != 60 {
		t.Fatalf("storage drifted: %v", *tpl.Exercises[0].Sets[0].WeightKg)
	}
	post(t, c, u+"/settings", "weight_unit=kg")
	post(t, c, u+"/workouts/start", "template=t1")
	get(t, c, u+"/log", "<th>KG</th>", `value="60"`, `data-unit="kg"`, `step="0.5"`)
}

// TestPlatesUnit: the plates list round-trips through the display unit
// (entered/shown in lb, stored kg, data-plates kg), survives a unit flip,
// and falls back to a per-unit default when unset.
func TestPlatesUnit(t *testing.T) {
	srv, s := newApp(t)
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	u := srv.URL

	post(t, c, u+"/settings", "weight_unit=lb&plates=45,35,25")
	if v, _ := s.Setting(context.Background(), "plates"); v != "20.412,15.876,11.34" {
		t.Fatalf("plates stored as %q, want kg", v)
	}
	get(t, c, u+"/profile", "Available plates (lb, comma separated)", `value="45,35,25"`, `placeholder="45,35,25,10,5,2.5"`, `name="plates_unit" value="lb"`)
	post(t, c, u+"/workouts/start", "template=t1")
	get(t, c, u+"/log", `data-unit="lb"`, `data-plates="20.412,15.876,11.34"`)
	post(t, c, u+"/log/cancel", "")

	// flipping the dropdown to kg while the form still carries the lb
	// rendering: plates are read as lb (plates_unit), not re-labelled kg (bwhy)
	post(t, c, u+"/settings", "weight_unit=kg&plates=45,35,25&plates_unit=lb")
	if v, _ := s.Setting(context.Background(), "plates"); v != "20.412,15.876,11.34" {
		t.Fatalf("plates re-labelled on a unit flip: %q", v)
	}
	// switching the unit alone leaves the stored kg list intact; the
	// profile form just renders it in kg now.
	get(t, c, u+"/profile", "Available plates (kg, comma separated)", `value="20.412,15.876,11.34"`, `placeholder="25,20,15,10,5,2.5,1.25"`)

	// unset / blank plates fall back to the display unit's default list,
	// still handed to the page in kg; kg is the default unit.
	post(t, c, u+"/settings", "weight_unit=kg&plates=+")
	post(t, c, u+"/workouts/start", "template=t1")
	get(t, c, u+"/log", `data-plates="25,20,15,10,5,2.5,1.25"`)
	post(t, c, u+"/log/cancel", "")
	post(t, c, u+"/settings", "weight_unit=lb&plates=")
	get(t, c, u+"/profile", "Available plates (lb, comma separated)", `name="plates" value=""`, `placeholder="45,35,25,10,5,2.5"`)
	post(t, c, u+"/workouts/start", "template=t1")
	get(t, c, u+"/log", `data-unit="lb"`, `data-plates="20.412,15.876,11.34,4.536,2.268,1.134"`)
}

func TestWeightUnitFormat(t *testing.T) {
	f := 60.0
	cases := []struct {
		u        weightUnit
		kg       float64
		want     string
		wantInt  int
		wantStep string
	}{
		{unitKg, 60, "60", 60, "0.5"},
		{unitKg, 62.5, "62.5", 63, "0.5"},
		{unitLb, 60, "132.3", 132, "2.5"},
		{unitLb, 100, "220.5", 221, "2.5"},
		{unitLb, 2.5, "5.5", 6, "2.5"},
	}
	for _, c := range cases {
		if got := c.u.fmt(c.kg); got != c.want {
			t.Errorf("%s fmt(%v) = %q, want %q", c.u, c.kg, got, c.want)
		}
		if got := c.u.fmtInt(c.kg); got != c.wantInt {
			t.Errorf("%s fmtInt(%v) = %d, want %d", c.u, c.kg, got, c.wantInt)
		}
		if got := c.u.step(); got != c.wantStep {
			t.Errorf("%s step() = %q", c.u, got)
		}
	}
	if unitLb.fmtPtr(nil) != "-" || unitLb.fmtPtr(&f) != "132.3" {
		t.Errorf("fmtPtr: %q %q", unitLb.fmtPtr(nil), unitLb.fmtPtr(&f))
	}
}

func TestAPISummary(t *testing.T) {
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	loc := time.FixedZone("X", 3600)
	h, err := New(s, t.TempDir(), loc)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	srv := httptest.NewServer(h)
	defer srv.Close()

	read := func() (map[string]any, string) {
		t.Helper()
		res, err := http.Get(srv.URL + "/api/summary")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("status %d", res.StatusCode)
		}
		if cc := res.Header.Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("Cache-Control = %q", cc)
		}
		var m map[string]any
		if err := json.NewDecoder(res.Body).Decode(&m); err != nil {
			t.Fatal(err)
		}
		return m, res.Header.Get("Content-Type")
	}

	m, ct := read()
	if ct != "application/json" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if m["sessions_7d"] != 0.0 || m["sessions_28d"] != 0.0 || m["minutes_7d"] != 0.0 || m["days_since_last"] != -1.0 {
		t.Fatalf("empty: %v", m)
	}
	if v, ok := m["last_finished_at"]; !ok || v != nil {
		t.Fatalf("empty: last_finished_at = %v (present %v), want null", v, ok)
	}

	end := now.Add(-48 * time.Hour)
	if err := s.PutWorkout(context.Background(), store.Workout{ID: "w", Name: "w", StartedAt: end.Add(-45 * time.Minute), EndedAt: &end}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutWorkout(context.Background(), store.Workout{ID: "live", Name: "live", StartedAt: now.Add(-5 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	m, _ = read()
	if m["sessions_7d"] != 1.0 || m["sessions_28d"] != 1.0 || m["minutes_7d"] != 45.0 || m["days_since_last"] != 2.0 {
		t.Fatalf("one finished + one live: %v", m)
	}
	if m["last_finished_at"] != "2026-03-08T13:00:00+01:00" {
		t.Fatalf("last_finished_at = %v", m["last_finished_at"])
	}
}
