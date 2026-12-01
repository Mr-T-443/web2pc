package webui

import (
	"sync"
	"time"
)

const maxSeriesPoints = 120

// TelemetryPoint captures a single 2s telemetry sample for live dashboard charts.
type TelemetryPoint struct {
	Ts          int64   `json:"ts"`
	CPUPct      float64 `json:"cpu_pct"`
	MemPct      float64 `json:"mem_pct"`
	HeapMB      float64 `json:"heap_mb"`
	Goroutines  int     `json:"goroutines"`
	NetRxKBps   float64 `json:"net_rx_kbps"`
	NetTxKBps   float64 `json:"net_tx_kbps"`
	CallsDelta  int64   `json:"calls_delta"`
	ErrorsDelta int64   `json:"errors_delta"`
	AvgMs       int64   `json:"avg_ms"`
}

type seriesRing struct {
	mu         sync.Mutex
	buf        [maxSeriesPoints]TelemetryPoint
	head       int
	count      int
	lastCalls  int64
	lastErrors int64
	lastTs     int64
}

func (r *seriesRing) Record(
	cpuPct, memPct, heapMB float64,
	goroutines int,
	netRxKBps, netTxKBps float64,
	totalCalls, totalErrors, avgMs int64,
) TelemetryPoint {
	now := time.Now().Unix()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.count > 0 && now == r.lastTs {
		idx := (r.head + r.count - 1) % maxSeriesPoints
		return r.buf[idx]
	}
	callsDelta := max(int64(0), totalCalls-r.lastCalls)
	errsDelta := max(int64(0), totalErrors-r.lastErrors)
	r.lastCalls = totalCalls
	r.lastErrors = totalErrors
	r.lastTs = now
	pt := TelemetryPoint{
		Ts:          now,
		CPUPct:      float64(int(cpuPct*10)) / 10,
		MemPct:      float64(int(memPct*10)) / 10,
		HeapMB:      heapMB,
		Goroutines:  goroutines,
		NetRxKBps:   netRxKBps,
		NetTxKBps:   netTxKBps,
		CallsDelta:  callsDelta,
		ErrorsDelta: errsDelta,
		AvgMs:       avgMs,
	}
	if r.count < maxSeriesPoints {
		slot := (r.head + r.count) % maxSeriesPoints
		r.buf[slot] = pt
		r.count++
	} else {
		r.buf[r.head] = pt
		r.head = (r.head + 1) % maxSeriesPoints
	}
	return pt
}

func (r *seriesRing) Snapshot() []TelemetryPoint {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]TelemetryPoint, r.count)
	for i := range r.count {
		out[i] = r.buf[(r.head+i)%maxSeriesPoints]
	}
	return out
}

