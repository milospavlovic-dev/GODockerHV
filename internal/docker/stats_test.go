package docker

import (
	"math"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
)

func cpuStats(total, system uint64, online uint32, percpu int) container.StatsResponse {
	var s container.StatsResponse
	s.CPUStats.CPUUsage.TotalUsage = total
	s.CPUStats.SystemUsage = system
	s.CPUStats.OnlineCPUs = online
	s.CPUStats.CPUUsage.PercpuUsage = make([]uint64, percpu)
	return s
}

func TestComputeCPUPercentIsDeltaBetweenPolls(t *testing.T) {
	id := t.Name()
	t.Cleanup(func() { dropSample(id) })

	if got := computeCPUPercent(id, cpuStats(1000, 10000, 4, 0)); got != 0 {
		t.Errorf("first poll = %v, want 0 (no previous sample)", got)
	}
	got := computeCPUPercent(id, cpuStats(1500, 12000, 4, 0))
	if want := 100.0; math.Abs(got-want) > 1e-9 {
		t.Errorf("second poll = %v, want %v (500/2000 * 4 CPUs * 100)", got, want)
	}
}

func TestComputeCPUPercentClampsCounterResetToZero(t *testing.T) {
	id := t.Name()
	t.Cleanup(func() { dropSample(id) })

	computeCPUPercent(id, cpuStats(5000, 50000, 2, 0))
	if got := computeCPUPercent(id, cpuStats(100, 51000, 2, 0)); got != 0 {
		t.Errorf("after container restart (counter went backwards) = %v, want 0", got)
	}
	if got := computeCPUPercent(id, cpuStats(200, 51000, 2, 0)); got != 0 {
		t.Errorf("with no system time elapsed = %v, want 0", got)
	}
}

func TestComputeCPUPercentFallsBackToPerCPUCount(t *testing.T) {
	id := t.Name()
	t.Cleanup(func() { dropSample(id) })

	computeCPUPercent(id, cpuStats(0, 0, 0, 8))
	got := computeCPUPercent(id, cpuStats(100, 1000, 0, 8))
	if want := 80.0; math.Abs(got-want) > 1e-9 {
		t.Errorf("with OnlineCPUs=0 and 8 per-CPU entries = %v, want %v", got, want)
	}

	id2 := id + "-none"
	t.Cleanup(func() { dropSample(id2) })
	computeCPUPercent(id2, cpuStats(0, 0, 0, 0))
	got = computeCPUPercent(id2, cpuStats(100, 1000, 0, 0))
	if want := 10.0; math.Abs(got-want) > 1e-9 {
		t.Errorf("with no CPU count at all = %v, want %v (treated as 1 CPU)", got, want)
	}
}

func dropSample(id string) {
	cpuSamplesMu.Lock()
	defer cpuSamplesMu.Unlock()
	delete(cpuSamples, id)
}

func TestOldSamplesAreDropped(t *testing.T) {
	gone, id := t.Name()+"-gone", t.Name()
	t.Cleanup(func() { dropSample(id) })
	computeCPUPercent(gone, cpuStats(1000, 10000, 1, 0))
	cpuSamplesMu.Lock()
	old := cpuSamples[gone]
	old.at = time.Now().Add(-2 * sampleMaxAge)
	cpuSamples[gone] = old
	cpuSamplesMu.Unlock()
	computeCPUPercent(id, cpuStats(1000, 10000, 1, 0))
	cpuSamplesMu.Lock()
	defer cpuSamplesMu.Unlock()
	if _, ok := cpuSamples[gone]; ok {
		t.Errorf("the sample of a container that is gone was kept")
	}
}
