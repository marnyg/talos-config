// Server-rendered SVG: the band bar on every loop row and the chart of
// a loop's observations against its band. Drawn here, not in a script,
// so a phone with no internet and no JS sees the same picture. Every
// picture also has its numbers in text beside it: a zone is never told
// by colour alone.
package web

import (
	"fmt"
	"html/template"
	"math"
	"strings"
	"time"

	"github.com/marnyg/talos-config/homeostat/model"
)

// The bar shows excursions from -0.5 (well inside comfort) to 1.5
// (well past the viability edge): comfort a quarter, tolerated half,
// breach a quarter. A value beyond either end sits at the end.
const barLo, barHi = -0.5, 1.5

func barPos(x float64) float64 {
	p := (x - barLo) / (barHi - barLo)
	return math.Max(0, math.Min(1, p)) * 200
}

// bandBar draws a loop's position: zones, and a marker at x, hollow
// when confidence is under one half (the estimate is a guess).
func bandBar(b *model.Band, known bool, x, confidence float64, label string) template.HTML {
	if b == nil {
		return ""
	}
	var s strings.Builder
	fmt.Fprintf(&s, `<svg class="bar" viewBox="0 0 200 16" preserveAspectRatio="none" role="img" aria-label="%s">`, template.HTMLEscapeString(label))
	fmt.Fprintf(&s, `<rect class="z-comfort" x="0" y="4" width="%.1f" height="8"/>`, barPos(0))
	fmt.Fprintf(&s, `<rect class="z-tol" x="%.1f" y="4" width="%.1f" height="8"/>`, barPos(0), barPos(1)-barPos(0))
	fmt.Fprintf(&s, `<rect class="z-breach" x="%.1f" y="4" width="%.1f" height="8"/>`, barPos(1), 200-barPos(1))
	if known {
		cls := "marker"
		if confidence < 0.5 {
			cls += " hollow"
		}
		fmt.Fprintf(&s, `<rect class="%s" x="%.1f" y="1" width="4" height="14" rx="1"/>`, cls, math.Max(0, math.Min(196, barPos(x)-2)))
	}
	s.WriteString(`</svg>`)
	return template.HTML(s.String())
}

// point is one vertex of the estimate's path.
type point struct {
	t time.Time
	v float64
}

// estimatePath is how the variable moved as the loop believed it:
// held flat between readings, or growing at the drift rate (a linear
// loop's readings are mostly resets, and a line between them would
// show a fall that never happened).
func estimatePath(obs []model.Observation, d model.Drift, now time.Time) []point {
	var out []point
	for i, o := range obs {
		out = append(out, point{o.At, o.Value})
		end := now
		if i+1 < len(obs) {
			end = obs[i+1].At
		}
		v := o.Value
		if d.Kind == model.Linear {
			v = d.Project(o, end)
		}
		out = append(out, point{end, v})
	}
	return out
}

// chart draws observations (dots) and the estimate between them
// (line) over the band's zones. b may be nil for a signal.
func chart(obs []model.Observation, d model.Drift, b *model.Band, unit string, now time.Time) template.HTML {
	const W, H, left, right, top, bottom = 400.0, 200.0, 78.0, 6.0, 8.0, 22.0
	if len(obs) == 0 {
		return template.HTML(`<p class="muted">No observations yet: nothing to draw.</p>`)
	}
	path := estimatePath(obs, d, now)
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, p := range path {
		lo, hi = math.Min(lo, p.v), math.Max(hi, p.v)
	}
	if b != nil {
		lo, hi = math.Min(lo, math.Min(b.Comfort, b.Viable)), math.Max(hi, math.Max(b.Comfort, b.Viable))
	}
	if pad := (hi - lo) * 0.1; pad > 0 {
		lo, hi = lo-pad, hi+pad
	} else {
		lo, hi = lo-1, hi+1
	}
	t0, t1 := obs[0].At, now
	if !t1.After(t0) {
		t1 = t0.Add(time.Hour)
	}
	X := func(t time.Time) float64 {
		return left + (W-left-right)*float64(t.Sub(t0))/float64(t1.Sub(t0))
	}
	Y := func(v float64) float64 {
		return top + (H-top-bottom)*(1-(v-lo)/(hi-lo))
	}
	var s strings.Builder
	fmt.Fprintf(&s, `<svg class="chart" viewBox="0 0 %.0f %.0f" role="img" aria-label="observations against the band">`, W, H)
	if b != nil {
		// Zones from the comfort side outwards; for a band where low is
		// bad the picture is the same, upside down.
		yc, yv := Y(b.Comfort), Y(b.Viable)
		yLo, yHi := Y(lo), Y(hi)
		zone := func(cls string, y1, y2 float64) {
			if y1 > y2 {
				y1, y2 = y2, y1
			}
			fmt.Fprintf(&s, `<rect class="%s" x="%.1f" y="%.1f" width="%.1f" height="%.1f"/>`, cls, left, y1, W-left-right, y2-y1)
		}
		if b.Viable > b.Comfort {
			zone("z-comfort", yc, yLo)
			zone("z-tol", yv, yc)
			zone("z-breach", yHi, yv)
		} else {
			zone("z-comfort", yHi, yc)
			zone("z-tol", yc, yv)
			zone("z-breach", yv, yLo)
		}
		fmt.Fprintf(&s, `<line class="edge" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/>`, left, W-right, yc, yc)
		fmt.Fprintf(&s, `<line class="edge" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/>`, left, W-right, yv, yv)
		fmt.Fprintf(&s, `<text class="lbl" x="%.1f" y="%.1f" text-anchor="end">comfort %s</text>`, left-4, yc+4, num(b.Comfort))
		fmt.Fprintf(&s, `<text class="lbl" x="%.1f" y="%.1f" text-anchor="end">breach %s</text>`, left-4, yv+4, num(b.Viable))
	}
	var pts []string
	for _, p := range path {
		pts = append(pts, fmt.Sprintf("%.1f,%.1f", X(p.t), Y(p.v)))
	}
	fmt.Fprintf(&s, `<polyline class="est" points="%s"/>`, strings.Join(pts, " "))
	for _, o := range obs {
		cls := "obs"
		if o.Source == "self-report" {
			cls += " reported"
		}
		fmt.Fprintf(&s, `<circle class="%s" cx="%.1f" cy="%.1f" r="3"><title>%s at %s</title></circle>`,
			cls, X(o.At), Y(o.Value), template.HTMLEscapeString(withUnit(o.Value, unit)), o.At.In(now.Location()).Format("2006-01-02 15:04"))
	}
	fmt.Fprintf(&s, `<text class="lbl" x="%.1f" y="%.1f">%s</text>`, left, H-6, t0.In(now.Location()).Format("2 Jan"))
	fmt.Fprintf(&s, `<text class="lbl" x="%.1f" y="%.1f" text-anchor="end">now</text>`, W-right, H-6)
	s.WriteString(`</svg>`)
	return template.HTML(s.String())
}
