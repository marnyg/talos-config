// Tests for the health metrics, each from a ledger built event by event
// (ledger.OpenMemory, a fake clock): the store reduces with
// model.State.Apply exactly as in production.
package self

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/marnyg/talos-config/homeostat/authz"
	"github.com/marnyg/talos-config/homeostat/ledger"
	"github.com/marnyg/talos-config/homeostat/model"
)

// t0 is the start of every book; reads happen at end = t0 + 14 days.
var (
	t0  = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end = t0.Add(14 * 24 * time.Hour)
)

func days(n float64) time.Duration { return time.Duration(n * 24 * float64(time.Hour)) }

// book is a ledger written in time order.
type book struct {
	t     *testing.T
	l     *ledger.Ledger
	now   time.Time
	owner authz.Human
}

func newBook(t *testing.T) *book {
	t.Helper()
	b := &book{t: t, now: t0, owner: authz.ForTest(t, "phone")}
	l, err := ledger.OpenMemory(ledger.WithNow(func() time.Time { return b.now }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	b.l = l
	return b
}

// at moves the clock to t0 + d.
func (b *book) at(d time.Duration) *book { b.now = t0.Add(d); return b }

func (b *book) decree(evs ...model.Event) {
	b.t.Helper()
	if _, err := b.l.Decree(context.Background(), b.owner, evs...); err != nil {
		b.t.Fatal(err)
	}
}

// live sets loops and turns their shadow off.
func (b *book) live(ls ...model.Loop) {
	b.t.Helper()
	for _, l := range ls {
		b.decree(model.Event{Type: model.EvLoopSet, Loop: l.ID, Payload: model.MustPayload(l)})
		b.decree(model.Event{Type: model.EvLoopShadow, Loop: l.ID, Payload: model.MustPayload(model.Flag{On: false})})
	}
}

func (b *book) add(typ string, loop model.LoopID, payload any) int64 {
	b.t.Helper()
	e := model.Event{Type: typ, Loop: loop, Actor: model.System("engine")}
	if payload != nil {
		e.Payload = model.MustPayload(payload)
	}
	out, err := b.l.Append(context.Background(), e)
	if err != nil {
		b.t.Fatalf("%s %s: %v", typ, loop, err)
	}
	return out.Seq
}

// band appends band events: "out", "breach" or "in".
func (b *book) band(loop model.LoopID, moves ...string) {
	b.t.Helper()
	for _, m := range moves {
		b.add("band."+m, loop, model.BandChange{})
	}
}

// act appends one act and, unless result is "", its outcome.
func (b *book) act(loop model.LoopID, a model.Acted, result string) int64 {
	b.t.Helper()
	if a.Effector == "" {
		a.Effector = notify
	}
	seq := b.add(model.EvActed, loop, a)
	if result != "" {
		b.add(model.EvOutcome, loop, model.Outcome{Act: seq, Result: result})
	}
	return seq
}

func (b *book) done(loop model.LoopID, act int64) {
	b.t.Helper()
	if _, err := b.l.Witness(context.Background(), b.owner, model.Event{
		Type: model.EvOutcome, Loop: loop, Payload: model.MustPayload(model.Outcome{Act: act, Result: model.Done}),
	}); err != nil {
		b.t.Fatal(err)
	}
}

func (b *book) read(at time.Time, p map[string]string) (float64, error) {
	s := New(b.l, time.UTC)
	s.Now = func() time.Time { return at }
	return s.Read(context.Background(), model.SensorBinding{Kind: Kind, Params: p}, nil)
}

func (b *book) want(at time.Time, p map[string]string, want float64) {
	b.t.Helper()
	got, err := b.read(at, p)
	if err != nil || math.Abs(got-want) > 1e-9 {
		b.t.Errorf("%v at %s: got %v %v, want %v", p, at.Format(time.DateTime), got, err, want)
	}
}

func hloop(id model.LoopID, cooldown time.Duration) model.Loop {
	return model.Loop{
		ID: id, Domain: model.Household, Title: string(id),
		Sensor: model.SensorBinding{Kind: "http-json"},
		Band:   &model.Band{Comfort: 0, Viable: 1},
		Grants: []model.Grant{{Effector: notify, Tier: model.Remind, Cooldown: model.Duration(cooldown)}},
	}
}

func TestFlapping(t *testing.T) {
	b := newBook(t)
	b.live(hloop("a", 0), hloop("b", 0), hloop("c", 0), hloop("d", 0), hloop("gone", 0))
	b.at(days(2))
	b.band("c", "out", "in", "out", "in")
	b.band("d", "out")                                                        // d's excursion began before the window
	b.at(days(8))                                                             // the window is (day 7, day 14]
	b.band("a", "out", "in", "out", "in", "out", "in", "out")                 // 4 exits
	b.band("b", "out", "breach", "out", "breach", "out", "in")                // 1 exit: breach→out is no exit
	b.band("c", "out", "in", "out", "in")                                     // 2 exits here, 2 more before
	b.band("d", "breach", "out", "in", "out", "in", "out", "in", "out")       // 3 exits: the first breach is not one
	b.band("gone", "out", "in", "out", "in", "out", "in", "out", "in", "out") // retired below
	b.decree(model.Event{Type: model.EvLoopRetired, Loop: "gone"})

	b.want(end, map[string]string{"metric": Flapping}, 1)
	b.want(end, map[string]string{"metric": Flapping, "max": "2"}, 2)
	b.want(end, map[string]string{"metric": Flapping, "max": "1", "window": "14d"}, 3) // a, c, d
	b.want(end.Add(days(7)), map[string]string{"metric": Flapping, "max": "0"}, 0)
}

func TestChronic(t *testing.T) {
	b := newBook(t)
	b.live(hloop("x", 0), hloop("y", 0), hloop("z", 0), hloop("w", 0), hloop("v", 0))
	b.at(days(1))
	b.band("x", "out")
	b.band("y", "out")
	b.band("w", "out")
	b.band("v", "out")
	b.at(days(2))
	b.act("x", model.Acted{}, model.Delivered)
	b.act("y", model.Acted{Shadow: true}, "") // a would-have moved nothing
	b.act("w", model.Acted{}, model.Delivered)
	b.at(days(3))
	b.band("w", "in")
	b.at(days(4))
	b.band("w", "out") // a new excursion, not acted on
	b.at(days(5))
	b.band("v", "breach")
	b.at(days(6))
	b.act("v", model.Acted{Grant: 0}, model.Failed) // tried: a failed act is an act
	b.at(days(10))
	b.band("z", "out") // out, acted, but not for the whole window
	b.act("z", model.Acted{}, model.Delivered)

	b.want(end, map[string]string{"metric": Chronic}, 2) // x and v
	b.want(end, map[string]string{"metric": Chronic, "window": "3d"}, 3)
	b.want(t0.Add(days(7)), map[string]string{"metric": Chronic}, 0)
}

func TestStarved(t *testing.T) {
	b := newBook(t)
	ctxLoop := hloop("s6", time.Hour)
	ctxLoop.Context = []model.ContextRule{{When: model.Condition{Loop: "s2", Op: ">", Value: 0}, Effect: model.Activate}}
	b.live(hloop("s1", 24*time.Hour), hloop("s2", time.Hour), hloop("s3", time.Hour), hloop("s4", time.Hour),
		hloop("s5", 3*24*time.Hour), ctxLoop, hloop("s7", time.Hour), hloop("s8", time.Hour))
	b.decree(model.Event{Type: model.EvLoopPaused, Loop: "s7", Payload: model.MustPayload(model.Flag{On: true})})
	b.at(days(5))
	for _, id := range []model.LoopID{"s1", "s2", "s3", "s5", "s6", "s7", "s8"} {
		b.band(id, "out")
	}
	b.add(model.EvEscalated, "s3", model.Escalated{Acts: 3})
	b.add(model.EvProposed, "s8", model.Proposal{ID: "ask-s8", Kind: "act-once", Loop: "s8", Title: "act?"})
	b.at(days(13))
	b.band("s4", "out") // out, but not for the whole window
	b.act("s2", model.Acted{Shadow: true}, "")

	b.want(end, map[string]string{"metric": Starved}, 1) // s1
	// With nothing acting at all the system is quiet, not starving s1.
	b.want(end.Add(days(3)), map[string]string{"metric": Starved}, 0)
}

func TestEscalated(t *testing.T) {
	b := newBook(t)
	b.live(hloop("e1", 0), hloop("e2", 0), hloop("e3", 0))
	b.at(days(1))
	b.band("e1", "out")
	b.band("e2", "out")
	b.band("e3", "out")
	b.add(model.EvEscalated, "e1", model.Escalated{Acts: 3})
	b.add(model.EvEscalated, "e2", model.Escalated{Acts: 3})
	b.add(model.EvEscalated, "e3", model.Escalated{Acts: 3})
	b.band("e2", "in") // back in band: no longer escalated
	b.decree(model.Event{Type: model.EvLoopRetired, Loop: "e3"})
	b.want(end, map[string]string{"metric": Escalated}, 1)
}

func TestNudgeResponse(t *testing.T) {
	b := newBook(t)
	b.live(hloop("n", 0))
	p := map[string]string{"metric": NudgeResponse}
	b.want(end, p, 1) // nothing asked, nothing ignored

	b.at(days(-6)) // outside the 14-day window
	b.act("n", model.Acted{}, model.Delivered)
	b.at(days(11))
	answered := b.act("n", model.Acted{}, model.Delivered)
	late := b.act("n", model.Acted{}, model.Delivered)
	b.at(days(11.5))
	b.done("n", answered)
	b.at(days(12))
	b.act("n", model.Acted{}, model.Delivered)                           // ignored
	b.act("n", model.Acted{Shadow: true}, "")                            // reached no one
	b.act("n", model.Acted{Inform: true}, model.Delivered)               // a tell, not a nudge
	b.act("n", model.Acted{}, model.Failed)                              // never arrived
	b.act("n", model.Acted{Grant: 0, Effector: "task"}, model.Delivered) // not a nudge
	b.at(days(13))
	b.done("n", late) // two days late: not an answer
	b.at(days(14) - 2*time.Hour)
	b.act("n", model.Acted{}, model.Delivered) // fresh: not yet ignored
	fresh := b.act("n", model.Acted{}, model.Delivered)
	b.at(days(14) - time.Hour)
	b.done("n", fresh)

	b.want(end, p, 0.5) // answered, fresh / answered, late, ignored, fresh
}

func TestHealthErrors(t *testing.T) {
	b := newBook(t)
	for _, p := range []map[string]string{
		{"metric": Flapping, "window": "soon"},
		{"metric": Chronic, "window": "-1d"},
		{"metric": Flapping, "max": "-1"},
		{"metric": Flapping, "max": "a few"},
		{"metric": NudgeResponse, "window": "0s"},
	} {
		_, err := b.read(end, p)
		if err == nil || !strings.HasPrefix(err.Error(), Kind+" "+p["metric"]+": ") {
			t.Errorf("%v: err %v", p, err)
		}
	}
}
