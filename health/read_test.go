package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"
)

// The fixtures are built here with the library's encoder. No file a
// watch wrote is in this repository: those are the owner's health data.

var oslo = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Oslo")
	if err != nil {
		panic(err)
	}
	return loc
}()

// at is a wall-clock time in Oslo on 2026-11-20 plus `day` days.
func at(day, h, m, s int) time.Time { return time.Date(2026, 11, 20+day, h, m, s, 0, oslo) }

func encodeFIT(t *testing.T, kind typedef.File, mesgs ...proto.Message) []byte {
	t.Helper()
	id := mesgdef.NewFileId(nil).SetType(kind).SetManufacturer(typedef.ManufacturerGarmin).SetTimeCreated(at(0, 12, 0, 0))
	f := &proto.FIT{Messages: append([]proto.Message{id.ToMesg(nil)}, mesgs...)}
	var buf bytes.Buffer
	if err := encoder.New(&buf).Encode(f); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func monFull(ts time.Time) *mesgdef.Monitoring { return mesgdef.NewMonitoring(nil).SetTimestamp(ts) }

func mon16(ts time.Time) *mesgdef.Monitoring {
	return mesgdef.NewMonitoring(nil).SetTimestamp16(uint16(ts.Unix() - 631065600))
}

func steps(ts time.Time, n uint32) proto.Message {
	return monFull(ts).SetActivityType(typedef.ActivityTypeWalking).SetCycles(n).ToMesg(nil)
}

func stress(ts time.Time, level int16, battery int8) proto.Message {
	m := mesgdef.NewStressLevel(nil).SetStressLevelTime(ts).SetStressLevelValue(level).ToMesg(nil)
	m.Fields = append(m.Fields, proto.Field{
		FieldBase: &proto.FieldBase{Num: stressFieldBodyBattery, BaseType: basetype.Sint8, Scale: 1},
		Value:     proto.Int8(battery),
	})
	return m
}

func sleepEvent(ts time.Time, typ typedef.EventType) proto.Message {
	return mesgdef.NewEvent(nil).SetTimestamp(ts).SetEvent(eventSleep).SetEventType(typ).ToMesg(nil)
}

func level(ts time.Time, l typedef.SleepLevel) proto.Message {
	return mesgdef.NewSleepLevel(nil).SetTimestamp(ts).SetSleepLevel(l).ToMesg(nil)
}

func mustDecode(t *testing.T, b []byte) *decoded {
	t.Helper()
	d, err := decodeFIT(b)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDecodeRebuildsTheShortTimestamp(t *testing.T) {
	// One full timestamp, then messages that carry only its low 16
	// bits — including one past the point where those bits wrap.
	base := at(0, 10, 0, 0)
	wrap := base.Add(time.Duration(0x10000-(base.Unix()-631065600)&0xffff+60) * time.Second)
	d := mustDecode(t, encodeFIT(t, typedef.FileMonitoringB,
		monFull(base).SetHeartRate(60).ToMesg(nil),
		mon16(base.Add(time.Minute)).SetHeartRate(61).ToMesg(nil),
		mon16(wrap).SetHeartRate(62).ToMesg(nil),
		mon16(wrap.Add(time.Minute)).SetHeartRate(0).ToMesg(nil), // 0 is "no reading"
	))
	want := []point{{base.Unix(), 60}, {base.Unix() + 60, 61}, {wrap.Unix(), 62}}
	got := d.series[mHeartRate]
	if len(got) != len(want) {
		t.Fatalf("heart rate: got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("point %d: got %v want %v", i, got[i], want[i])
		}
	}
}

func TestDecodeStressAndBodyBattery(t *testing.T) {
	ts := at(0, 9, 0, 0)
	d := mustDecode(t, encodeFIT(t, typedef.FileMonitoringB,
		stress(ts, 37, 80),
		stress(ts.Add(time.Minute), -2, 79), // too active to measure: no stress, battery still reported
	))
	if got := d.series[mStress]; len(got) != 1 || got[0].V != 37 {
		t.Errorf("stress: %v", got)
	}
	if got := d.series[mBodyBattery]; len(got) != 2 || got[0].V != 80 || got[1].V != 79 {
		t.Errorf("body battery: %v", got)
	}
}

func TestDecodeRejectsWhatIsNotFIT(t *testing.T) {
	for _, b := range [][]byte{nil, []byte("hello"), fit("header only, no messages")} {
		if d, err := decodeFIT(b); err == nil {
			t.Errorf("decoded %q into %+v", b, d)
		}
	}
}

func day(t *testing.T, v *view, date string) map[string]float64 {
	t.Helper()
	for _, d := range v.days {
		if d.Date == date {
			return d.Vals
		}
	}
	t.Fatalf("no day %s in %v", date, v.days)
	return nil
}

func TestDayCountersBecomeIncrements(t *testing.T) {
	// Two days of a running step total, split over two files that
	// overlap by one reading. The reading stamped exactly at midnight
	// is the closing total of the day that ended.
	a := mustDecode(t, encodeFIT(t, typedef.FileMonitoringB,
		steps(at(0, 8, 0, 0), 100),
		steps(at(0, 18, 0, 0), 900),
		steps(at(1, 0, 0, 0), 1000), // closes day 0
	))
	b := mustDecode(t, encodeFIT(t, typedef.FileMonitoringB,
		steps(at(1, 0, 0, 0), 1000), // the same reading again
		steps(at(1, 7, 0, 0), 40),   // day 1 starts from zero
		steps(at(1, 9, 0, 0), 300),
		monFull(at(1, 9, 0, 0)).SetActivityType(typedef.ActivityTypeRunning).SetCycles(500).ToMesg(nil),
		// Cycles of something that is not on foot are not steps.
		monFull(at(1, 9, 5, 0)).SetActivityType(typedef.ActivityTypeCycling).SetCycles(77).ToMesg(nil),
	))
	for _, order := range [][]*decoded{{a, b}, {b, a}} {
		v := assemble(order, oslo)
		if got := day(t, v, "2026-11-20")[mSteps]; got != 1000 {
			t.Errorf("day 0: %v steps, want 1000", got)
		}
		if got := day(t, v, "2026-11-21")[mSteps]; got != 800 {
			t.Errorf("day 1: %v steps, want 800 (300 walking + 500 running)", got)
		}
	}
}

func TestDayCountersSurviveAGap(t *testing.T) {
	// Days are missing in between and the later total happens to be
	// higher: it is still a new day's count, not a rise since the old.
	v := assemble([]*decoded{mustDecode(t, encodeFIT(t, typedef.FileMonitoringB,
		steps(at(0, 20, 0, 0), 5000),
		steps(at(3, 9, 0, 0), 6000),
	))}, oslo)
	if got := day(t, v, "2026-11-23")[mSteps]; got != 6000 {
		t.Errorf("after a gap: %v steps, want 6000", got)
	}
}

func nightFile(t *testing.T, scored bool) []byte {
	mesgs := []proto.Message{
		sleepEvent(at(0, 23, 0, 0), typedef.EventTypeStart),
		sleepEvent(at(1, 7, 0, 0), typedef.EventTypeStop),
		// Each level is stamped with the time its stretch ends.
		level(at(1, 0, 0, 0), typedef.SleepLevelLight), // 23:00–00:00
		level(at(1, 1, 30, 0), typedef.SleepLevelDeep), // 00:00–01:30
		level(at(1, 2, 0, 0), typedef.SleepLevelAwake), // 01:30–02:00
		level(at(1, 5, 0, 0), typedef.SleepLevelLight), // 02:00–05:00
		level(at(1, 7, 0, 0), typedef.SleepLevelRem),   // 05:00–07:00
	}
	if scored {
		mesgs = append(mesgs, mesgdef.NewSleepAssessment(nil).SetOverallSleepScore(81).SetDeepSleepScore(70).ToMesg(nil))
	}
	return encodeFIT(t, typedef.File(49), mesgs...)
}

func TestSleepLevelsEndAtTheirTimestamp(t *testing.T) {
	// The watch writes a night more than once; the scored one wins.
	early := encodeFIT(t, typedef.File(49),
		sleepEvent(at(0, 23, 0, 0), typedef.EventTypeStart),
		level(at(1, 0, 0, 0), typedef.SleepLevelLight),
	)
	v := assemble([]*decoded{mustDecode(t, early), mustDecode(t, nightFile(t, true)), mustDecode(t, nightFile(t, false))}, oslo)
	if len(v.nights) != 1 {
		t.Fatalf("nights: %d, want 1", len(v.nights))
	}
	n := v.nights[0]
	h := int64(3600)
	for l, want := range map[typedef.SleepLevel]int64{
		typedef.SleepLevelLight: 4 * h, typedef.SleepLevelDeep: h + h/2,
		typedef.SleepLevelAwake: h / 2, typedef.SleepLevelRem: 2 * h,
	} {
		if n.Dur[l] != want {
			t.Errorf("%s: %d s, want %d", levelNames[l], n.Dur[l], want)
		}
	}
	if n.Asleep() != 7*h+h/2 {
		t.Errorf("asleep: %d", n.Asleep())
	}
	if n.Scores["score"] != 81 {
		t.Errorf("scores: %v", n.Scores)
	}
}

func TestBucketsMeanAndSum(t *testing.T) {
	v := &view{loc: oslo, series: map[string][]point{
		mHeartRate: {{0, 50}, {30, 70}, {60, 80}},
		mSteps:     {{0, 10}, {30, 20}, {60, 5}},
	}}
	hr, step := v.buckets(mHeartRate, 0, 1000, 60)
	if step != 60 || len(hr) != 2 || hr[0].V != 60 || hr[0].Min != 50 || hr[0].Max != 70 || hr[1].V != 80 {
		t.Errorf("heart rate: %+v", hr)
	}
	st, _ := v.buckets(mSteps, 0, 1000, 60)
	if len(st) != 2 || st[0].V != 30 || st[1].V != 5 {
		t.Errorf("steps: %+v", st)
	}
	// A window that would be more rows than a chart has pixels is
	// answered at a wider step, not refused.
	var long []point
	for i := int64(0); i < 3*maxBuckets; i++ {
		long = append(long, point{i * 60, 1})
	}
	v.series[mStress] = long
	if got, step := v.buckets(mStress, 0, 1<<40, 60); len(got) > maxBuckets+1 || step <= 60 {
		t.Errorf("%d buckets at step %d, want at most %d at a wider step", len(got), step, maxBuckets)
	}
}

// store puts a file into dir the way the archive does.
func store(t *testing.T, dir string, body []byte) {
	t.Helper()
	a := open(t, dir)
	defer a.Close()
	if _, err := a.Put(sumOf(body), body, "test", "x.fit", time.Now()); err != nil {
		t.Fatal(err)
	}
}

func getJSON(t *testing.T, u, token string, into any) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusOK && into != nil {
		if err := json.Unmarshal(b, into); err != nil {
			t.Fatalf("%s: %v in %s", u, err, b)
		}
	}
	return resp.StatusCode
}

func TestLibraryFollowsTheIndex(t *testing.T) {
	dir := t.TempDir()
	l := newLibrary(dir, oslo)
	if err := l.refresh(); err != nil { // nothing stored yet
		t.Fatal(err)
	}
	store(t, dir, encodeFIT(t, typedef.FileMonitoringB, steps(at(0, 8, 0, 0), 100)))
	store(t, dir, fit("stored by the archive on its header alone; not decodable"))
	if err := l.refresh(); err != nil {
		t.Fatal(err)
	}
	if s := l.cur.Load(); s.files != 1 || s.failed != 1 || len(s.series[mSteps]) != 1 {
		t.Fatalf("after two files: %d decoded, %d failed, steps %v", s.files, s.failed, s.series[mSteps])
	}

	// A line the archive is still appending is left for the next look.
	next := encodeFIT(t, typedef.FileMonitoringB, steps(at(0, 9, 0, 0), 250))
	store(t, dir, next)
	idx := filepath.Join(dir, "index.jsonl")
	whole, err := os.ReadFile(idx)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(idx, whole[:len(whole)-10], 0o640); err != nil {
		t.Fatal(err)
	}
	if err := l.refresh(); err != nil {
		t.Fatal(err)
	}
	if s := l.cur.Load(); s.files != 1 {
		t.Fatalf("read a torn line: %d files", s.files)
	}
	if err := os.WriteFile(idx, whole, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := l.refresh(); err != nil {
		t.Fatal(err)
	}
	s := l.cur.Load()
	if s.files != 2 || day(t, s.view, "2026-11-20")[mSteps] != 250 {
		t.Fatalf("after the line completed: %d files, days %v", s.files, s.days)
	}
}

func TestReadSurface(t *testing.T) {
	dir := t.TempDir()
	body := encodeFIT(t, typedef.FileMonitoringB,
		monFull(at(0, 10, 0, 0)).SetHeartRate(60).ToMesg(nil),
		mon16(at(0, 10, 1, 0)).SetHeartRate(70).ToMesg(nil),
		steps(at(0, 10, 2, 0), 123),
	)
	store(t, dir, body)
	store(t, dir, nightFile(t, true))
	l := newLibrary(dir, oslo)
	if err := l.refresh(); err != nil {
		t.Fatal(err)
	}
	const token = "0123456789abcdef0123456789abcdef"
	srv := httptest.NewServer(readHandler(l, token))
	defer srv.Close()

	// Every data route wants the token; the probe does not.
	for _, p := range []string{"/v1/stats", "/v1/series/heart_rate", "/v1/daily", "/v1/sleep", "/v1/sleep/stages", "/v1/hrv", "/v1/activities"} {
		if code := getJSON(t, srv.URL+p, "", nil); code != http.StatusUnauthorized {
			t.Errorf("%s without a token: %d", p, code)
		}
		if code := getJSON(t, srv.URL+p, "wrong", nil); code != http.StatusUnauthorized {
			t.Errorf("%s with a wrong token: %d", p, code)
		}
		if code := getJSON(t, srv.URL+p, token, nil); code != http.StatusOK {
			t.Errorf("%s with the token: %d", p, code)
		}
	}
	if code := getJSON(t, srv.URL+"/healthz", "", nil); code != http.StatusOK {
		t.Errorf("/healthz: %d", code)
	}
	// Nothing here hands out a stored file.
	for _, p := range []string{"/v1/fit/" + sumOf(body), "/fit/" + sumOf(body)[:2] + "/" + sumOf(body) + ".fit", "/index.jsonl"} {
		if code := getJSON(t, srv.URL+p, token, nil); code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", p, code)
		}
	}
	if code := getJSON(t, srv.URL+"/v1/series/nonsense", token, nil); code != http.StatusBadRequest {
		t.Errorf("unknown series: %d", code)
	}

	var hr []struct{ T, V, Min, Max float64 }
	from, to := at(0, 0, 0, 0).UnixMilli(), at(1, 0, 0, 0).UnixMilli()
	u := srv.URL + "/v1/series/heart_rate?step=3600000&from=" + jsonInt(from) + "&to=" + jsonInt(to)
	getJSON(t, u, token, &hr)
	if len(hr) != 1 || hr[0].V != 65 || hr[0].Min != 60 || hr[0].Max != 70 || hr[0].T != float64(at(0, 10, 0, 0).UnixMilli()) {
		t.Errorf("hourly heart rate: %+v", hr)
	}
	// At the samples' own pace the two readings are one stretch. A
	// reading two hours on is another, and a null row between them
	// tells a chart not to draw a line across.
	store(t, dir, encodeFIT(t, typedef.FileMonitoringB, monFull(at(0, 12, 0, 0)).SetHeartRate(90).ToMesg(nil)))
	if err := l.refresh(); err != nil {
		t.Fatal(err)
	}
	var gapped []struct {
		T int64
		V *float64
	}
	getJSON(t, srv.URL+"/v1/series/heart_rate?step=60000&from="+jsonInt(from)+"&to="+jsonInt(to), token, &gapped)
	if len(gapped) != 4 || gapped[0].V == nil || gapped[1].V == nil || gapped[2].V != nil || gapped[3].V == nil ||
		gapped[2].T <= gapped[1].T || gapped[2].T >= gapped[3].T {
		t.Errorf("gap marking: %+v", gapped)
	}
	// Outside the window: nothing, as an empty list and not null.
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/series/heart_rate?from=0&to=1000", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(bytes.TrimSpace(b)) != "[]" {
		t.Errorf("empty window: %s", b)
	}

	var days []map[string]any
	getJSON(t, srv.URL+"/v1/daily", token, &days)
	if len(days) != 1 || days[0]["date"] != "2026-11-20" || days[0]["steps"] != 123.0 || days[0]["hr_max"] != 90.0 {
		t.Errorf("daily: %v", days)
	}

	var nights []map[string]any
	getJSON(t, srv.URL+"/v1/sleep", token, &nights)
	if len(nights) != 1 || nights[0]["date"] != "2026-11-21" || nights[0]["asleep_s"] != 27000.0 || nights[0]["score"] != 81.0 {
		t.Errorf("sleep: %v", nights)
	}

	var stages []struct {
		T     int64
		Stage int
		Level string
	}
	getJSON(t, srv.URL+"/v1/sleep/stages", token, &stages)
	if len(stages) != 6 || stages[0].T != at(0, 23, 0, 0).UnixMilli() || stages[0].Level != "light" ||
		stages[1].Level != "deep" || stages[5].Stage != 0 || stages[5].T != at(1, 7, 0, 0).UnixMilli() {
		t.Errorf("stages: %+v", stages)
	}
}

func jsonInt(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestReadRefusesToRunOpenByDefault(t *testing.T) {
	if err := readCmd([]string{"-data", t.TempDir()}); err == nil {
		t.Fatal("read started without a token and without -open")
	}
	short := filepath.Join(t.TempDir(), "token")
	os.WriteFile(short, []byte("hunter2\n"), 0o600)
	if err := readCmd([]string{"-data", t.TempDir(), "-token-file", short}); err == nil {
		t.Fatal("read accepted a 7-character token")
	}
}
