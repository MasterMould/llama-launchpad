package telemetry

import (
	"bufio"
	"context"
	"encoding/csv"
	"fmt"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type GPUStats struct {
	Index         int       `json:"index"`
	Name          string    `json:"name"`
	MemoryUsedMB  int       `json:"memory_used_mb"`
	MemoryTotalMB int       `json:"memory_total_mb"`
	Utilization   int       `json:"utilization"`
	Temperature   int       `json:"temperature"`
	PowerDraw     float64   `json:"power_draw"`
	Timestamp     time.Time `json:"timestamp"`
}

type CPUStats struct {
	Cores       int       `json:"cores"`
	Goroutines  int       `json:"goroutines"`
	LoadAverage float64   `json:"load_average"`
	Timestamp   time.Time `json:"timestamp"`
}

type MemoryStats struct {
	TotalMB   int64     `json:"total_mb"`
	UsedMB    int64     `json:"used_mb"`
	FreeMB    int64     `json:"free_mb"`
	Timestamp time.Time `json:"timestamp"`
}

type RuntimeHealth struct {
	RuntimeID      string    `json:"runtime_id"`
	PID            int       `json:"pid"`
	CPUPercent     float64   `json:"cpu_percent"`
	MemoryMB       int       `json:"memory_mb"`
	ThreadCount    int       `json:"thread_count"`
	OpenFileCount  int       `json:"open_file_count"`
	LastSeen       time.Time `json:"last_seen"`
}

type Snapshot struct {
	GPUs     []GPUStats      `json:"gpus"`
	CPU      CPUStats        `json:"cpu"`
	Memory   MemoryStats     `json:"memory"`
	Runtimes []RuntimeHealth `json:"runtimes"`
}

type Event struct {
	Type    string      `json:"type"`
	Payload interface{} `json:"payload"`
}

type Telemetry struct {
	mu sync.RWMutex

	gpus     []GPUStats
	cpu      CPUStats
	memory   MemoryStats
	runtimes []RuntimeHealth

	Events chan Event

	ctx    context.Context
	cancel context.CancelFunc
}

func New() *Telemetry {
	ctx, cancel := context.WithCancel(context.Background())

	return &Telemetry{
		Events: make(chan Event, 64),
		ctx:    ctx,
		cancel: cancel,
	}
}

func (t *Telemetry) Start() {
	go t.gpuLoop()
	go t.cpuLoop()
	go t.memoryLoop()
}

func (t *Telemetry) Stop() {
	t.cancel()
}

func (t *Telemetry) Snapshot() Snapshot {
	t.mu.RLock()
	defer t.mu.RUnlock()

	return Snapshot{
		GPUs:     append([]GPUStats{}, t.gpus...),
		CPU:      t.cpu,
		Memory:   t.memory,
		Runtimes: append([]RuntimeHealth{}, t.runtimes...),
	}
}

func (t *Telemetry) gpuLoop() {
	ticker := time.NewTicker(2 * time.Second)

	defer ticker.Stop()

	for {
		select {
		case <-t.ctx.Done():
			return

		case <-ticker.C:
			gpus, err := queryNVIDIA()
			if err != nil {
				continue
			}

			t.mu.Lock()
			t.gpus = gpus
			t.mu.Unlock()

			t.Events <- Event{
				Type:    "telemetry.gpu.updated",
				Payload: gpus,
			}
		}
	}
}

func (t *Telemetry) cpuLoop() {
	ticker := time.NewTicker(3 * time.Second)

	defer ticker.Stop()

	for {
		select {
		case <-t.ctx.Done():
			return

		case <-ticker.C:
			stats := CPUStats{
				Cores:       runtime.NumCPU(),
				Goroutines:  runtime.NumGoroutine(),
				LoadAverage: readLoadAverage(),
				Timestamp:   time.Now(),
			}

			t.mu.Lock()
			t.cpu = stats
			t.mu.Unlock()

			t.Events <- Event{
				Type:    "telemetry.cpu.updated",
				Payload: stats,
			}
		}
	}
}

func (t *Telemetry) memoryLoop() {
	ticker := time.NewTicker(4 * time.Second)

	defer ticker.Stop()

	for {
		select {
		case <-t.ctx.Done():
			return

		case <-ticker.C:
			stats := readMemory()

			t.mu.Lock()
			t.memory = stats
			t.mu.Unlock()

			t.Events <- Event{
				Type:    "telemetry.memory.updated",
				Payload: stats,
			}
		}
	}
}

func queryNVIDIA() ([]GPUStats, error) {
	cmd := exec.Command(
		"nvidia-smi",
		"--query-gpu=index,name,memory.used,memory.total,utilization.gpu,temperature.gpu,power.draw",
		"--format=csv,noheader,nounits",
	)

	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}

	reader := csv.NewReader(strings.NewReader(string(output)))

	rows, err := reader.ReadAll()
	if err != nil {
		return nil, err
	}

	result := []GPUStats{}

	for _, row := range rows {
		if len(row) < 7 {
			continue
		}

		index, _ := strconv.Atoi(strings.TrimSpace(row[0]))
		memUsed, _ := strconv.Atoi(strings.TrimSpace(row[2]))
		memTotal, _ := strconv.Atoi(strings.TrimSpace(row[3]))
		util, _ := strconv.Atoi(strings.TrimSpace(row[4]))
		temp, _ := strconv.Atoi(strings.TrimSpace(row[5]))
		power, _ := strconv.ParseFloat(strings.TrimSpace(row[6]), 64)

		result = append(result, GPUStats{
			Index:         index,
			Name:          strings.TrimSpace(row[1]),
			MemoryUsedMB:  memUsed,
			MemoryTotalMB: memTotal,
			Utilization:   util,
			Temperature:   temp,
			PowerDraw:     power,
			Timestamp:     time.Now(),
		})
	}

	return result, nil
}

func readLoadAverage() float64 {
	data, err := exec.Command("cat", "/proc/loadavg").Output()
	if err != nil {
		return 0
	}

	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0
	}

	value, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0
	}

	return value
}

func readMemory() MemoryStats {
	file, err := exec.Command("cat", "/proc/meminfo").Output()
	if err != nil {
		return MemoryStats{}
	}

	scanner := bufio.NewScanner(strings.NewReader(string(file)))

	values := map[string]int64{}

	for scanner.Scan() {
		line := scanner.Text()

		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}

		key := strings.TrimSuffix(fields[0], ":")
		value, _ := strconv.ParseInt(fields[1], 10, 64)

		values[key] = value
	}

	total := values["MemTotal"] / 1024
	free := values["MemAvailable"] / 1024
	used := total - free

	return MemoryStats{
		TotalMB:   total,
		UsedMB:    used,
		FreeMB:    free,
		Timestamp: time.Now(),
	}
}

func ReadRuntimeHealth(pid int, runtimeID string) RuntimeHealth {
	cmd := exec.Command(
		"ps",
		"-p", strconv.Itoa(pid),
		"-o", "%cpu,rss,nlwp",
		"--no-headers",
	)

	output, err := cmd.Output()
	if err != nil {
		return RuntimeHealth{
			RuntimeID: runtimeID,
			PID:       pid,
			LastSeen:  time.Now(),
		}
	}

	fields := strings.Fields(string(output))

	if len(fields) < 3 {
		return RuntimeHealth{
			RuntimeID: runtimeID,
			PID:       pid,
			LastSeen:  time.Now(),
		}
	}

	cpu, _ := strconv.ParseFloat(fields[0], 64)
	rssKB, _ := strconv.Atoi(fields[1])
	threads, _ := strconv.Atoi(fields[2])

	return RuntimeHealth{
		RuntimeID:   runtimeID,
		PID:         pid,
		CPUPercent:  cpu,
		MemoryMB:    rssKB / 1024,
		ThreadCount: threads,
		LastSeen:    time.Now(),
	}
}

func PrettyGPU(g GPUStats) string {
	return fmt.Sprintf(
		"%s | %d%% GPU | %d/%d MB VRAM | %dC",
		g.Name,
		g.Utilization,
		g.MemoryUsedMB,
		g.MemoryTotalMB,
		g.Temperature,
	)
}
