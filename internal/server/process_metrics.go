package server

import "github.com/laikait/lotus/internal/metrics"

// processStats is what the operating system says about this process. A field
// that the platform cannot report has its Has flag false and is left out of
// the metrics, so a missing series never looks like a zero.
type processStats struct {
	ResidentBytes    float64
	HasResident      bool
	OpenFDs          float64
	HasOpenFDs       bool
	CPUSeconds       float64
	HasCPU           bool
	StartTimeSeconds float64 // seconds since the epoch
	HasStartTime     bool
}

// writeProcessMetrics writes the standard process_* series that Prometheus
// clients export. They are the numbers a long run (the soak test) watches for
// leaks: the Go runtime's own figures do not show memory the runtime did not
// allocate (cgo, mapped files) or leaked file descriptors.
func writeProcessMetrics(w *metrics.Writer, st processStats) {
	if st.HasResident {
		w.Gauge("process_resident_memory_bytes", "Resident memory of the process, in bytes.", st.ResidentBytes)
	}
	if st.HasOpenFDs {
		w.Gauge("process_open_fds", "Open file descriptors (handles on Windows).", st.OpenFDs)
	}
	if st.HasCPU {
		w.Counter("process_cpu_seconds_total", "User and system CPU time of the process, in seconds.", st.CPUSeconds)
	}
	if st.HasStartTime {
		w.Gauge("process_start_time_seconds", "When the process started, in seconds since the epoch.", st.StartTimeSeconds)
	}
}
