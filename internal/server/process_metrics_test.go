package server

import (
	"bytes"
	"runtime"
	"strings"
	"testing"

	"github.com/laikait/lotus/internal/metrics"
)

func TestProcessMetricsLeaveOutWhatIsUnknown(t *testing.T) {
	var buf bytes.Buffer
	w := metrics.NewWriter(&buf)
	writeProcessMetrics(w, processStats{ResidentBytes: 1234, HasResident: true})
	if err := w.Err(); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "process_resident_memory_bytes 1234") {
		t.Fatalf("resident memory missing:\n%s", out)
	}
	for _, name := range []string{"process_open_fds", "process_cpu_seconds_total", "process_start_time_seconds"} {
		if strings.Contains(out, name) {
			t.Errorf("%s written although the platform did not report it:\n%s", name, out)
		}
	}
}

func TestProcessMetricsTypes(t *testing.T) {
	var buf bytes.Buffer
	w := metrics.NewWriter(&buf)
	writeProcessMetrics(w, processStats{
		ResidentBytes: 1, HasResident: true, OpenFDs: 2, HasOpenFDs: true,
		CPUSeconds: 3, HasCPU: true, StartTimeSeconds: 4, HasStartTime: true,
	})
	out := buf.String()
	for _, want := range []string{
		"# TYPE process_resident_memory_bytes gauge",
		"# TYPE process_open_fds gauge",
		"# TYPE process_cpu_seconds_total counter",
		"# TYPE process_start_time_seconds gauge",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// On the platforms that have a reader the numbers must be plausible.
func TestReadProcessIsPlausible(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("no process reader on " + runtime.GOOS)
	}
	st := readProcess()
	if !st.HasResident || st.ResidentBytes < 1<<20 {
		t.Errorf("resident memory = %v (has %v)", st.ResidentBytes, st.HasResident)
	}
	if !st.HasOpenFDs || st.OpenFDs < 3 {
		t.Errorf("open fds = %v (has %v)", st.OpenFDs, st.HasOpenFDs)
	}
	if !st.HasCPU || st.CPUSeconds < 0 {
		t.Errorf("cpu = %v (has %v)", st.CPUSeconds, st.HasCPU)
	}
	if runtime.GOOS == "windows" || st.HasStartTime {
		// Started in the past, and not before 2020.
		if !st.HasStartTime || st.StartTimeSeconds < 1577836800 {
			t.Errorf("start time = %v (has %v)", st.StartTimeSeconds, st.HasStartTime)
		}
	}
	// CPU time never goes back.
	var sink float64
	for i := 0; i < 5_000_000; i++ {
		sink += float64(i)
	}
	_ = sink
	if again := readProcess(); again.CPUSeconds < st.CPUSeconds {
		t.Errorf("cpu went back: %v then %v", st.CPUSeconds, again.CPUSeconds)
	}
}

func TestMetricsEndpointHasProcessSeries(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("no process reader on " + runtime.GOOS)
	}
	var buf bytes.Buffer
	w := metrics.NewWriter(&buf)
	writeProcessMetrics(w, readProcess())
	if !strings.Contains(buf.String(), "process_resident_memory_bytes") {
		t.Fatalf("no process series:\n%s", buf.String())
	}
}
