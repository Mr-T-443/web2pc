import { useEffect, useRef } from 'react';
import uPlot from 'uplot';
import 'uplot/dist/uPlot.min.css';

export interface SeriesConfig {
  label: string;
  stroke: string;
  fill?: string;
  unit?: string;
}

interface MetricChartProps {
  title: string;
  subtitle?: string;
  timestamps: number[];
  seriesData: number[][];
  seriesConfig: SeriesConfig[];
  height?: number;
  yRange?: [number, number];
  theme: 'dark' | 'light';
}

export function MetricChart({
  title,
  subtitle,
  timestamps,
  seriesData,
  seriesConfig,
  height = 175,
  yRange,
  theme,
}: MetricChartProps) {
  const hostRef = useRef<HTMLDivElement | null>(null);
  const plotRef = useRef<uPlot | null>(null);
  const configRef = useRef(seriesConfig);
  configRef.current = seriesConfig;

  const yMin = yRange?.[0];
  const yMax = yRange?.[1];

  useEffect(() => {
    const el = hostRef.current;
    if (!el) return;

    const styles = getComputedStyle(document.documentElement);
    const gridColor = styles.getPropertyValue('--chart-grid').trim() || 'rgba(148,163,184,0.12)';
    const axisColor = styles.getPropertyValue('--chart-axis').trim() || '#7a879e';

    const opts: uPlot.Options = {
      width: Math.max(240, el.clientWidth),
      height,
      cursor: { drag: { x: false, y: false } },
      scales: {
        x: { time: true },
        y: yMin !== undefined && yMax !== undefined ? { auto: false, range: [yMin, yMax] } : { auto: true },
      },
      axes: [
        {
          stroke: axisColor,
          grid: { stroke: gridColor, width: 1 },
          ticks: { stroke: gridColor },
          font: '11px Inter, system-ui, sans-serif',
        },
        {
          stroke: axisColor,
          grid: { stroke: gridColor, width: 1 },
          ticks: { stroke: gridColor },
          size: 46,
          font: '11px Inter, system-ui, sans-serif',
        },
      ],
      series: [
        { label: 'Time' },
        ...configRef.current.map((s) => ({
          label: s.label,
          stroke: s.stroke,
          fill: s.fill,
          width: 2,
          points: { show: false },
          value: (_u: uPlot, v: number | null) =>
            v == null ? '—' : `${v.toFixed(1)}${s.unit ?? ''}`,
        })),
      ],
    };

    const seedTs = [Math.floor(Date.now() / 1000)];
    const seedData: uPlot.AlignedData = [
      seedTs,
      ...configRef.current.map(() => [0]),
    ];

    plotRef.current?.destroy();
    plotRef.current = new uPlot(opts, seedData, el);

    const ro = new ResizeObserver((entries) => {
      const width = Math.floor(entries[0]?.contentRect.width ?? 0);
      if (width > 120 && plotRef.current) {
        plotRef.current.setSize({ width, height });
      }
    });
    ro.observe(el);

    return () => {
      ro.disconnect();
      plotRef.current?.destroy();
      plotRef.current = null;
    };
  }, [theme, height, yMin, yMax]);

  useEffect(() => {
    if (!plotRef.current || timestamps.length === 0) return;
    plotRef.current.setData([timestamps, ...seriesData] as uPlot.AlignedData);
  }, [timestamps, seriesData]);

  return (
    <div
      className="rounded-xl border p-4"
      style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
    >
      <div className="mb-2 flex items-baseline justify-between gap-2">
        <h3 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
          {title}
        </h3>
        {subtitle && (
          <span className="font-mono-code tabular-nums text-xs" style={{ color: 'var(--text-muted)' }}>
            {subtitle}
          </span>
        )}
      </div>
      <div ref={hostRef} className="w-full overflow-hidden" />
    </div>
  );
}

