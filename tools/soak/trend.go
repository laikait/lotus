package main

import (
	"fmt"
	"math"
)

// Sample is one scrape of the metrics endpoint: the seconds since the run
// began and the series the soak test watches.
type Sample struct {
	Elapsed float64            `json:"elapsed_s"`
	Values  map[string]float64 `json:"values"`
}

// Limit is how fast one series may grow. Growth is the slope of a straight
// line fitted to the second half of the run, so a start-up that fills caches
// does not count and a slow leak that a single before/after pair would miss
// does.
type Limit struct {
	Metric  string  // series name in /metrics
	Label   string  // name in the report
	PerHour float64 // allowed growth per hour, in Unit
	Unit    string
	Scale   float64 // multiplies the raw value to get Unit (bytes to MiB: 1/2^20)
	// Required means the platform must report the series: if it is missing the
	// run is invalid, never a pass. Only a series that this platform cannot
	// have (Required false) is skipped.
	Required bool
}

// Verdict is the result for one series.
type Verdict struct {
	Metric       string  `json:"metric"`
	Status       string  `json:"status"` // pass, fail, skipped, invalid, inconclusive
	SlopePerHour float64 `json:"slope_per_hour"`
	LimitPerHour float64 `json:"limit_per_hour"`
	Unit         string  `json:"unit"`
	Points       int     `json:"points"`
	First        float64 `json:"first"`
	Last         float64 `json:"last"`
	Note         string  `json:"note,omitempty"`
}

// Slope returns the least-squares slope of ys against xs (y per x). It needs
// at least two points whose x values are not all the same.
func Slope(xs, ys []float64) (float64, bool) {
	n := len(xs)
	if n < 2 || n != len(ys) {
		return 0, false
	}
	var mx, my float64
	for i := range xs {
		mx += xs[i]
		my += ys[i]
	}
	mx /= float64(n)
	my /= float64(n)
	var sxy, sxx float64
	for i := range xs {
		dx := xs[i] - mx
		sxy += dx * (ys[i] - my)
		sxx += dx * dx
	}
	if sxx == 0 || math.IsNaN(sxy) || math.IsInf(sxy, 0) {
		return 0, false
	}
	return sxy / sxx, true
}

// Evaluate judges every limit against the samples. Only samples in the second
// half of the observed time count. A series that the server never reported is
// "skipped" (the platform has no such figure); one that is reported but with
// fewer than minPoints values in the window is "invalid", never a pass: a run
// with holes proves nothing. A window shorter than minWindow seconds is
// "inconclusive": over a few minutes the noise of a busy server is larger than
// any limit once it is extrapolated to an hour. ran is the real length of the
// run in seconds (the second half is counted from half of it, and a series
// that stopped before the end has a gap up to it); 0 means "up to the last
// sample". A series with a stretch longer
// than maxGap seconds without a value in the second half (also at its end; 0
// turns the check off) is "invalid" too: it stopped being reported while the
// others went on.
func Evaluate(samples []Sample, limits []Limit, minPoints int, minWindow, maxGap, ran float64) []Verdict {
	total := ran // the real length of the run; 0 = up to the last sample
	for _, s := range samples {
		if s.Elapsed > total {
			total = s.Elapsed
		}
	}
	var out []Verdict
	for _, l := range limits {
		var ts []float64 // the same points as xs, in seconds
		v := Verdict{Metric: l.Label, LimitPerHour: l.PerHour, Unit: l.Unit}
		seen := false
		var xs, ys []float64
		for _, s := range samples {
			val, ok := s.Values[l.Metric]
			if !ok {
				continue
			}
			seen = true
			if s.Elapsed >= total/2 {
				xs = append(xs, s.Elapsed/3600)
				ts = append(ts, s.Elapsed)
				ys = append(ys, val*l.Scale)
			}
		}
		if !seen {
			if l.Required {
				v.Status, v.Note = "invalid", "the server never reported this series, which this platform must report"
			} else {
				v.Status, v.Note = "skipped", "the server does not report this series on this platform"
			}
			out = append(out, v)
			continue
		}
		v.Points = len(xs)
		if len(ys) > 0 {
			v.First, v.Last = ys[0], ys[len(ys)-1]
		}
		if maxGap > 0 && len(xs) > 0 {
			prev, worst := total/2, 0.0
			for _, t := range ts {
				worst, prev = math.Max(worst, t-prev), t
			}
			worst = math.Max(worst, total-prev)
			if worst > maxGap {
				v.Status, v.Note = "invalid", fmt.Sprintf("no value for %.0f s at one point of the second half (limit %.0f s)", worst, maxGap)
				out = append(out, v)
				continue
			}
		}
		if len(xs) < minPoints {
			v.Status, v.Note = "invalid", fmt.Sprintf("only %d samples in the second half, need %d", len(xs), minPoints)
			out = append(out, v)
			continue
		}
		if span := ts[len(ts)-1] - ts[0]; span < minWindow {
			v.Status, v.Note = "inconclusive", fmt.Sprintf("the judged window is %.0f s, shorter than the %.0f s needed: noise would read as growth", span, minWindow)
			out = append(out, v)
			continue
		}
		slope, ok := Slope(xs, ys)
		if !ok {
			v.Status, v.Note = "invalid", "the samples do not span any time"
			out = append(out, v)
			continue
		}
		v.SlopePerHour = slope
		if slope > l.PerHour {
			v.Status = "fail"
		} else {
			v.Status = "pass"
		}
		out = append(out, v)
	}
	return out
}
