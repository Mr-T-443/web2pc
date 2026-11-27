package sysinfo

import "runtime"

// RuntimeStats reports lightweight Go process memory, goroutine, and GC telemetry.
type RuntimeStats struct {
	HeapAllocMB  float64 `json:"heap_alloc_mb"`
	SysMB        float64 `json:"sys_mb"`
	Goroutines   int     `json:"goroutines"`
	NumGC        uint32  `json:"num_gc"`
	LastGCPauseM float64 `json:"last_gc_pause_ms"`
}

// ProcessRuntime samples current Go runtime memory and goroutine counts.
func ProcessRuntime() RuntimeStats {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	var pauseMs float64
	if ms.NumGC > 0 {
		idx := (ms.NumGC + 255) % 256
		pauseMs = float64(ms.PauseNs[idx]) / 1e6
	}
	return RuntimeStats{
		HeapAllocMB:  round1Dec(float64(ms.HeapAlloc) / (1024 * 1024)),
		SysMB:        round1Dec(float64(ms.Sys) / (1024 * 1024)),
		Goroutines:   runtime.NumGoroutine(),
		NumGC:        ms.NumGC,
		LastGCPauseM: float64(int(pauseMs*100)) / 100,
	}
}

func round1Dec(v float64) float64 {
	return float64(int(v*10)) / 10
}
