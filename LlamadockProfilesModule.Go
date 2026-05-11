package profiles

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"llamadock/internal/discovery"
	"llamadock/internal/telemetry"
)

type Profile struct {
	Name        string `json:"name"`
	Description string `json:"description"`

	Context    *int `json:"context,omitempty"`
	Threads    *int `json:"threads,omitempty"`
	Batch      *int `json:"batch,omitempty"`
	GPULayers  *int `json:"gpu_layers,omitempty"`
	Temperature *float64 `json:"temperature,omitempty"`

	FlashAttention *bool `json:"flash_attention,omitempty"`
	Mlock          *bool `json:"mlock,omitempty"`
	NoMMap         *bool `json:"no_mmap,omitempty"`

	Host *string `json:"host,omitempty"`
	Port *int    `json:"port,omitempty"`

	Parent string `json:"parent,omitempty"`

	Tags []string `json:"tags,omitempty"`
}

type ResolvedProfile struct {
	Name string `json:"name"`

	Context   int `json:"context"`
	Threads   int `json:"threads"`
	Batch     int `json:"batch"`
	GPULayers int `json:"gpu_layers"`

	FlashAttention bool `json:"flash_attention"`
	Mlock          bool `json:"mlock"`
	NoMMap         bool `json:"no_mmap"`

	Host string `json:"host"`
	Port int    `json:"port"`

	Warnings []string `json:"warnings"`
}

type Manager struct {
	profiles map[string]Profile
}

func NewManager() *Manager {
	m := &Manager{
		profiles: map[string]Profile{},
	}

	m.seedDefaults()

	return m
}

func (m *Manager) seedDefaults() {
	m.Register(Profile{
		Name:        "balanced",
		Description: "Balanced GPU inference",

		Context:   intPtr(8192),
		Batch:     intPtr(512),
		GPULayers: intPtr(999),

		FlashAttention: boolPtr(true),
		Mlock:          boolPtr(true),

		Tags: []string{"default", "gpu"},
	})

	m.Register(Profile{
		Name:        "low-vram",
		Description: "Reduced VRAM usage",

		Context:   intPtr(4096),
		Batch:     intPtr(128),
		GPULayers: intPtr(24),

		FlashAttention: boolPtr(true),

		Tags: []string{"gpu", "memory"},
	})

	m.Register(Profile{
		Name:        "cpu-only",
		Description: "CPU-only inference",

		Context:   intPtr(4096),
		Threads:   intPtr(16),
		GPULayers: intPtr(0),

		Mlock: boolPtr(true),

		Tags: []string{"cpu"},
	})

	m.Register(Profile{
		Name:        "long-context",
		Description: "Extended context window",

		Context:   intPtr(32768),
		Batch:     intPtr(64),
		GPULayers: intPtr(999),

		FlashAttention: boolPtr(true),

		Tags: []string{"context"},
	})
}

func (m *Manager) Register(profile Profile) {
	m.profiles[profile.Name] = profile
}

func (m *Manager) Get(name string) (Profile, bool) {
	p, ok := m.profiles[name]
	return p, ok
}

func (m *Manager) List() []Profile {
	result := []Profile{}

	for _, p := range m.profiles {
		result = append(result, p)
	}

	return result
}

func (m *Manager) Resolve(
	name string,
	model discovery.Model,
	gpus []telemetry.GPUStats,
) (ResolvedProfile, error) {

	profile, ok := m.Get(name)
	if !ok {
		return ResolvedProfile{}, fmt.Errorf("profile not found")
	}

	resolved := ResolvedProfile{
		Name: name,

		Context:   4096,
		Threads:   discovery.SuggestedThreads(),
		Batch:     256,
		GPULayers: 0,

		FlashAttention: false,
		Mlock:          false,
		NoMMap:         false,

		Host: "0.0.0.0",
		Port: 8080,

		Warnings: []string{},
	}

	if profile.Parent != "" {
		parent, err := m.Resolve(profile.Parent, model, gpus)
		if err != nil {
			return ResolvedProfile{}, err
		}

		resolved = parent
	}

	applyProfile(&resolved, profile)

	applyModelRecommendations(&resolved, model)

	applyHardwareRecommendations(&resolved, model, gpus)

	validateProfile(&resolved, model)

	return resolved, nil
}

func applyProfile(r *ResolvedProfile, p Profile) {
	if p.Context != nil {
		r.Context = *p.Context
	}

	if p.Threads != nil {
		r.Threads = *p.Threads
	}

	if p.Batch != nil {
		r.Batch = *p.Batch
	}

	if p.GPULayers != nil {
		r.GPULayers = *p.GPULayers
	}

	if p.FlashAttention != nil {
		r.FlashAttention = *p.FlashAttention
	}

	if p.Mlock != nil {
		r.Mlock = *p.Mlock
	}

	if p.NoMMap != nil {
		r.NoMMap = *p.NoMMap
	}

	if p.Host != nil {
		r.Host = *p.Host
	}

	if p.Port != nil {
		r.Port = *p.Port
	}
}

func applyModelRecommendations(
	r *ResolvedProfile,
	model discovery.Model,
) {
	params := strings.ToUpper(model.Parameters)
	quant := strings.ToUpper(model.Quantization)

	switch {
	case strings.Contains(params, "70B"):
		r.Context = min(r.Context, 4096)
		r.Batch = min(r.Batch, 128)

	case strings.Contains(params, "34B"):
		r.Batch = min(r.Batch, 256)

	case strings.Contains(params, "14B"):
		r.Batch = min(r.Batch, 512)

	case strings.Contains(params, "7B"):
		r.Context = max(r.Context, 8192)

	case strings.Contains(params, "3B"):
		r.Context = max(r.Context, 16384)
	}

	if strings.Contains(quant, "Q8") {
		r.Batch = min(r.Batch, 128)
	}

	if strings.Contains(quant, "F16") {
		r.Batch = min(r.Batch, 64)
	}

	if model.Architecture == "MoE" {
		r.Batch = min(r.Batch, 128)
	}
}

func applyHardwareRecommendations(
	r *ResolvedProfile,
	model discovery.Model,
	gpus []telemetry.GPUStats,
) {
	if len(gpus) == 0 {
		r.GPULayers = 0
		r.FlashAttention = false

		r.Warnings = append(
			r.Warnings,
			"no GPU detected, falling back to CPU inference",
		)

		return
	}

	totalVRAM := 0

	for _, gpu := range gpus {
		totalVRAM += gpu.MemoryTotalMB
	}

	totalGB := float64(totalVRAM) / 1024

	switch {
	case totalGB >= 24:
		r.GPULayers = 999

	case totalGB >= 12:
		r.GPULayers = max(r.GPULayers, 40)

	case totalGB >= 8:
		r.GPULayers = min(r.GPULayers, 24)

	default:
		r.GPULayers = min(r.GPULayers, 12)
		r.Batch = min(r.Batch, 64)
	}

	if totalGB < 8 && r.Context > 8192 {
		r.Warnings = append(
			r.Warnings,
			"high context may exceed available VRAM",
		)
	}

	if strings.Contains(model.Parameters, "70B") && totalGB < 24 {
		r.Warnings = append(
			r.Warnings,
			"70B model may not fit comfortably in available VRAM",
		)
	}
}

func validateProfile(
	r *ResolvedProfile,
	model discovery.Model,
) {
	if r.Context > 65536 {
		r.Warnings = append(
			r.Warnings,
			"very large context size may reduce throughput",
		)
	}

	if r.Batch > 2048 {
		r.Warnings = append(
			r.Warnings,
			"extremely large batch size may destabilize inference",
		)
	}

	if r.Threads <= 0 {
		r.Threads = 4
	}

	if r.Port <= 0 {
		r.Port = 8080
	}
}

func (m *Manager) ExportJSON() ([]byte, error) {
	return json.MarshalIndent(m.List(), "", "  ")
}

func (m *Manager) ImportJSON(data []byte) error {
	var profiles []Profile

	if err := json.Unmarshal(data, &profiles); err != nil {
		return err
	}

	for _, p := range profiles {
		if p.Name == "" {
			return errors.New("profile missing name")
		}

		m.Register(p)
	}

	return nil
}

func EstimateVRAM(
	model discovery.Model,
	context int,
) float64 {

	base := model.SizeGB

	ctxCost := float64(context) / 8192 * 1.5

	total := base + ctxCost

	return math.Round(total*100) / 100
}

func intPtr(v int) *int {
	return &v
}

func boolPtr(v bool) *bool {
	return &v
}

func floatPtr(v float64) *float64 {
	return &v
}

func stringPtr(v string) *string {
	return &v
}

func min(a, b int) int {
	if a < b {
		return a
	}

	return b
}

func max(a, b int) int {
	if a > b {
		return a
	}

	return b
}
