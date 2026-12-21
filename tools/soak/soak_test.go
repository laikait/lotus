package main

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func series(n int, step float64, f func(i int) float64) []Sample {
	var out []Sample
	for i := 0; i < n; i++ {
		out = append(out, Sample{Elapsed: float64(i) * step, Values: map[string]float64{"go_goroutines": f(i)}})
	}
	return out
}

var goLimit = []Limit{{Metric: "go_goroutines", Label: "goroutines", PerHour: 2, Unit: "per hour", Scale: 1}}

func TestSlope(t *testing.T) {
	got, ok := Slope([]float64{0, 1, 2, 3}, []float64{1, 3, 5, 7})
	if !ok || math.Abs(got-2) > 1e-9 {
		t.Fatalf("slope %v %v", got, ok)
	}
	if _, ok := Slope([]float64{1}, []float64{1}); ok {
		t.Error("one point has no slope")
	}
	if _, ok := Slope([]float64{2, 2, 2}, []float64{1, 2, 3}); ok {
		t.Error("no time between the points")
	}
	if _, ok := Slope([]float64{1, 2}, []float64{1}); ok {
		t.Error("lengths differ")
	}
}

func TestEvaluateFlatPasses(t *testing.T) {
	// 40 samples a minute apart (2400 s run), noise of +-1 around 50.
	s := series(41, 60, func(i int) float64 { return 50 + float64(i%3-1) })
	v := Evaluate(s, goLimit, 10, 0, 0, 0)[0]
	if v.Status != "pass" {
		t.Fatalf("%+v", v)
	}
}

func TestEvaluateLeakFails(t *testing.T) {
	// One goroutine every 2 minutes is 30 an hour: far over the limit of 2.
	s := series(41, 60, func(i int) float64 { return 50 + float64(i)/2 })
	v := Evaluate(s, goLimit, 10, 0, 0, 0)[0]
	if v.Status != "fail" || v.SlopePerHour < 25 || v.SlopePerHour > 35 {
		t.Fatalf("%+v", v)
	}
}

func TestEvaluateIgnoresWarmUp(t *testing.T) {
	// Steep growth in the first half, then flat: the warm-up must not count.
	s := series(41, 60, func(i int) float64 {
		if i < 20 {
			return float64(i) * 10
		}
		return 200
	})
	if v := Evaluate(s, goLimit, 10, 0, 0, 0)[0]; v.Status != "pass" {
		t.Fatalf("%+v", v)
	}
}

func TestEvaluateDecreasePasses(t *testing.T) {
	s := series(41, 60, func(i int) float64 { return 500 - float64(i)*5 })
	if v := Evaluate(s, goLimit, 10, 0, 0, 0)[0]; v.Status != "pass" || v.SlopePerHour >= 0 {
		t.Fatalf("%+v", v)
	}
}

func TestEvaluateIrregularTimes(t *testing.T) {
	// Samples missing in the middle (scrapes failed) but a clear trend: the
	// slope uses the real times, not the sample numbers.
	var s []Sample
	for _, sec := range []float64{0, 60, 120, 600, 660, 1200, 1260, 1800, 1860, 2400, 2460, 3000, 3060, 3600} {
		s = append(s, Sample{Elapsed: sec, Values: map[string]float64{"go_goroutines": 100 + sec/360}}) // 10 per hour
	}
	v := Evaluate(s, goLimit, 5, 0, 0, 0)[0]
	if v.Status != "fail" || math.Abs(v.SlopePerHour-10) > 0.01 {
		t.Fatalf("%+v", v)
	}
}

func TestEvaluateTooFewSamplesIsInvalidNotPass(t *testing.T) {
	s := series(41, 60, func(i int) float64 { return 50 })
	// A hole: nothing in the second half.
	for i := range s {
		if s[i].Elapsed >= 1200 {
			delete(s[i].Values, "go_goroutines")
		}
	}
	v := Evaluate(s, goLimit, 10, 0, 0, 0)[0]
	if v.Status != "invalid" {
		t.Fatalf("%+v", v)
	}
}

func TestEvaluateSkipsASeriesThatIsNeverReported(t *testing.T) {
	s := series(41, 60, func(i int) float64 { return 50 })
	l := []Limit{{Metric: "process_open_fds", Label: "fds", PerHour: 1, Scale: 1}}
	if v := Evaluate(s, l, 10, 0, 0, 0)[0]; v.Status != "skipped" {
		t.Fatalf("%+v", v)
	}
}

func TestEvaluateScale(t *testing.T) {
	var s []Sample
	for i := 0; i < 41; i++ { // 1 MiB every 60 s = 60 MiB per hour
		s = append(s, Sample{Elapsed: float64(i) * 60, Values: map[string]float64{"r": float64(i) * (1 << 20)}})
	}
	v := Evaluate(s, []Limit{{Metric: "r", Label: "r", PerHour: 8, Scale: 1.0 / (1 << 20)}}, 10, 0, 0, 0)[0]
	if v.Status != "fail" || math.Abs(v.SlopePerHour-60) > 0.01 {
		t.Fatalf("%+v", v)
	}
}

func TestParseMetrics(t *testing.T) {
	text := `# HELP go_goroutines Goroutines.
# TYPE go_goroutines gauge
go_goroutines 42
lotus_requests_total{site="a"} 7
process_resident_memory_bytes 1.5e+07
process_open_fds 12 1700000000
go_memstats_heap_inuse_bytes 100
`
	got, err := ParseMetrics(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	if got["go_goroutines"] != 42 || got["process_resident_memory_bytes"] != 1.5e7 || got["process_open_fds"] != 12 || got["go_memstats_heap_inuse_bytes"] != 100 {
		t.Fatalf("%v", got)
	}
	if _, ok := got["lotus_requests_total"]; ok {
		t.Error("read a series it was not asked for")
	}
	if _, err := ParseMetrics(strings.NewReader("go_goroutines lots\n")); err == nil {
		t.Error("accepted a value that is not a number")
	}
	if _, err := ParseMetrics(strings.NewReader("go_goroutines\n")); err == nil {
		// no space: it is not a sample line at all, so it is ignored
		t.Log("a bare name is ignored")
	}
}

func TestRunNeedsAProgram(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run(context.Background(), nil, &out, &errOut); code == 0 {
		t.Error("-lotus is required")
	}
	// A run too short for the number of samples is refused before anything starts.
	if code := run(context.Background(), []string{"-lotus", "x", "-duration", "10s", "-interval", "5s"}, &out, &errOut); code == 0 || !strings.Contains(errOut.String(), "too few samples") {
		t.Errorf("code %d: %s", code, errOut.String())
	}
}

// A real, short run against a real lotus program: the plumbing, not the
// growth limits (a few seconds say nothing about a leak).
func TestSmokeRun(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the server")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("needs the go command to build the server")
	}
	exe := filepath.Join(t.TempDir(), "lotus")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", exe, "../../cmd/lotus").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	jsonPath := filepath.Join(t.TempDir(), "soak.json")
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{
		"-lotus", exe, "-duration", "12s", "-interval", "250ms", "-min-samples", "5", "-min-window", "1s", "-connections", "8",
		"-reload-every", "3s", "-json", jsonPath,
		// Twelve seconds cannot show a leak, and a start-up reads as growth
		// when it is extrapolated to an hour: the limits are opened wide.
		"-max-goroutine-growth", "1e9", "-max-rss-growth", "1e9", "-max-fd-growth", "1e9", "-max-heap-growth", "1e9",
	}, &out, &errOut)
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out.String(), errOut.String())
	}
	data, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	var rep Report
	if err := json.Unmarshal(data, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Requests < 100 || rep.Errors != 0 || rep.Reloads < 2 || len(rep.Samples) < 20 || len(rep.Verdicts) != 4 {
		t.Fatalf("requests %d errors %d reloads %d samples %d verdicts %d", rep.Requests, rep.Errors, rep.Reloads, len(rep.Samples), len(rep.Verdicts))
	}
	for _, v := range rep.Verdicts {
		if runtime.GOOS == "linux" || runtime.GOOS == "windows" {
			if v.Status != "pass" {
				t.Errorf("%+v", v)
			}
		}
	}

	// A limit that the start-up growth must exceed makes the run fail.
	out.Reset()
	errOut.Reset()
	code = run(context.Background(), []string{
		"-lotus", exe, "-duration", "6s", "-interval", "250ms", "-min-samples", "5", "-min-window", "1s", "-connections", "8", "-reload-every", "0",
		"-max-heap-growth", "-1000000", "-max-goroutine-growth", "1e9", "-max-rss-growth", "1e9", "-max-fd-growth", "1e9",
	}, &out, &errOut)
	if code != 2 || !strings.Contains(out.String(), "FAIL") {
		t.Errorf("an impossible limit must fail: code %d\n%s", code, out.String())
	}
}

func TestInterruptedRunFails(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the server")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("needs the go command to build the server")
	}
	exe := filepath.Join(t.TempDir(), "lotus")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", exe, "../../cmd/lotus").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// The deadline must fall after the server has started (a slow runner needs several seconds for that) and well
	// before the 1-minute run ends.
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	var out, errOut bytes.Buffer
	code := run(ctx, []string{"-lotus", exe, "-duration", "1m", "-interval", "100ms", "-min-samples", "5", "-reload-every", "0"}, &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "interrupted") {
		t.Fatalf("code %d\n%s\n%s", code, out.String(), errOut.String())
	}
}

func TestEvaluateRequiredSeriesMissingIsInvalid(t *testing.T) {
	s := series(41, 60, func(i int) float64 { return 50 })
	l := []Limit{{Metric: "process_open_fds", Label: "fds", PerHour: 1, Scale: 1, Required: true}}
	if v := Evaluate(s, l, 10, 0, 0, 0)[0]; v.Status != "invalid" {
		t.Fatalf("a series that must be there and is not is %q", v.Status)
	}
}

func TestEvaluateShortWindowIsInconclusive(t *testing.T) {
	// Perfectly flat, but only 20 minutes judged: not enough to call it a pass.
	s := series(41, 60, func(i int) float64 { return 50 })
	if v := Evaluate(s, goLimit, 10, 3600, 0, 0)[0]; v.Status != "inconclusive" {
		t.Fatalf("%+v", v)
	}
	if v := Evaluate(s, goLimit, 10, 600, 0, 0)[0]; v.Status != "pass" {
		t.Fatalf("%+v", v)
	}
}

func TestRunRefusesNaNLimits(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"-lotus", "x", "-max-fd-growth", "NaN"}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "must be a number") {
		t.Errorf("code %d: %s", code, errOut.String())
	}
}

func TestShortRunIsInconclusiveNotPass(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the server")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("needs the go command to build the server")
	}
	exe := filepath.Join(t.TempDir(), "lotus")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", exe, "../../cmd/lotus").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"-lotus", exe, "-duration", "6s", "-interval", "250ms", "-min-samples", "5", "-reload-every", "0"}, &out, &errOut)
	if code != 3 || !strings.Contains(out.String(), "INCONCLUSIVE") {
		t.Fatalf("code %d\n%s\n%s", code, out.String(), errOut.String())
	}
}

func TestEvaluateASeriesThatStopsIsInvalid(t *testing.T) {
	// Two series; "b" stops being reported for the last third while "a" goes on.
	var s []Sample
	for i := 0; i < 41; i++ {
		v := map[string]float64{"a": 50}
		if i < 28 {
			v["b"] = 50
		}
		s = append(s, Sample{Elapsed: float64(i) * 60, Values: v})
	}
	limits := []Limit{{Metric: "a", Label: "a", PerHour: 1, Scale: 1}, {Metric: "b", Label: "b", PerHour: 1, Scale: 1}}
	got := Evaluate(s, limits, 5, 0, 300, 0)
	if got[0].Status != "pass" || got[1].Status != "invalid" {
		t.Fatalf("%+v", got)
	}
	// With no gap limit the hole is not noticed (the check is the point of the argument).
	if Evaluate(s, limits, 5, 0, 0, 0)[1].Status != "pass" {
		t.Fatal("gap check should be off with 0")
	}
}

func TestEvaluateGapToTheEndOfTheRun(t *testing.T) {
	// The series stops at 10,440 s, other scrapes went on to 10,680 s, the run
	// ended at 10,800 s: 360 s without the series, over the limit of 300 s.
	var s []Sample
	for sec := 0.0; sec <= 10680; sec += 60 {
		v := map[string]float64{"a": 50}
		if sec <= 10440 {
			v["b"] = 50
		}
		s = append(s, Sample{Elapsed: sec, Values: v})
	}
	limits := []Limit{{Metric: "b", Label: "b", PerHour: 1, Scale: 1}}
	if v := Evaluate(s, limits, 5, 0, 300, 10800)[0]; v.Status != "invalid" {
		t.Fatalf("%+v", v)
	}
	// Exactly the allowed gap is fine (no rounding through hours).
	var u []Sample
	for sec := 3600.0; sec <= 7140; sec += 60 {
		u = append(u, Sample{Elapsed: sec, Values: map[string]float64{"b": 50}})
	}
	u = append(u, Sample{Elapsed: 7440, Values: map[string]float64{"b": 50}})
	u = append(u, Sample{Elapsed: 7500, Values: map[string]float64{"b": 50}})
	if v := Evaluate(u, limits, 5, 0, 300, 0)[0]; v.Status != "pass" {
		t.Fatalf("%+v", v)
	}
}
