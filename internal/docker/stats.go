package docker

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
)

// cpuSample is the previous poll's raw CPU counters for one container, kept
// in memory so CPU% can be computed as a delta between successive polls
// (every 2-5s from the dashboard) rather than trusting ContainerStatsOneShot's
// own precpu_stats field, which isn't guaranteed to reflect a meaningful
// prior reading for an isolated one-shot call.
type cpuSample struct {
	totalUsage  uint64
	systemUsage uint64
}

var (
	cpuSamplesMu sync.Mutex
	cpuSamples   = map[string]cpuSample{}
)

// Stats is one poll tick's resource snapshot for a running VM. Zero-valued
// (and simply omitted by the caller) for stopped VMs — there's nothing to
// measure.
type Stats struct {
	CPUPercent float64 `json:"cpu_percent"`
	MemUsedMB  uint64  `json:"mem_used_mb"`
	MemLimitMB uint64  `json:"mem_limit_mb"`
}

// FetchStats gets a single stats sample for a running container and turns
// it into a CPU% (delta against the last poll, see cpuSample above) and
// memory usage in MB.
func FetchStats(ctx context.Context, cli *client.Client, containerID string) (Stats, error) {
	reader, err := cli.ContainerStatsOneShot(ctx, containerID)
	if err != nil {
		return Stats{}, err
	}
	defer reader.Body.Close()

	var raw container.StatsResponse
	if err := json.NewDecoder(reader.Body).Decode(&raw); err != nil {
		return Stats{}, err
	}

	used := raw.MemoryStats.Usage
	if v, ok := raw.MemoryStats.Stats["inactive_file"]; ok && v < used {
		used -= v
	}

	return Stats{
		CPUPercent: computeCPUPercent(containerID, raw),
		MemUsedMB:  used / (1024 * 1024),
		MemLimitMB: raw.MemoryStats.Limit / (1024 * 1024),
	}, nil
}

func computeCPUPercent(containerID string, cur container.StatsResponse) float64 {
	cpuSamplesMu.Lock()
	defer cpuSamplesMu.Unlock()

	prev, hadPrev := cpuSamples[containerID]
	cpuSamples[containerID] = cpuSample{
		totalUsage:  cur.CPUStats.CPUUsage.TotalUsage,
		systemUsage: cur.CPUStats.SystemUsage,
	}
	if !hadPrev {
		return 0
	}

	cpuDelta := float64(cur.CPUStats.CPUUsage.TotalUsage) - float64(prev.totalUsage)
	sysDelta := float64(cur.CPUStats.SystemUsage) - float64(prev.systemUsage)
	if cpuDelta <= 0 || sysDelta <= 0 {
		return 0
	}

	onlineCPUs := float64(cur.CPUStats.OnlineCPUs)
	if onlineCPUs == 0 {
		onlineCPUs = float64(len(cur.CPUStats.CPUUsage.PercpuUsage))
	}
	if onlineCPUs == 0 {
		onlineCPUs = 1
	}
	return (cpuDelta / sysDelta) * onlineCPUs * 100.0
}

// forgetStats drops a removed container's previous sample so its map entry
// doesn't linger forever after the container is gone.
func forgetStats(containerID string) {
	cpuSamplesMu.Lock()
	delete(cpuSamples, containerID)
	cpuSamplesMu.Unlock()
}
