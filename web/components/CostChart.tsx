import { shortDate, usd } from "@/lib/format";
import type { Bucket, Granularity } from "@/lib/api/types";

/**
 * Cost over time, as inline SVG.
 *
 * No charting library. The dashboard needs one bar chart, and pulling a
 * hundred kilobytes of runtime plus its React version constraints into the
 * dependency tree to draw rectangles is a poor trade at this size. When the
 * product needs real interaction, that is the moment to take the dependency.
 */
export function CostChart({
  buckets,
  granularity,
}: {
  buckets: Bucket[];
  granularity: Granularity;
}) {
  if (buckets.length === 0) {
    return <div className="empty">No spend recorded in this range.</div>;
  }

  const values = buckets.map((b) => Number(b.totals.cost_usd));
  const peak = Math.max(...values, 0);

  const width = 100;
  const height = 30;
  const gap = buckets.length > 60 ? 0.1 : 0.6;
  const slot = width / buckets.length;
  const barWidth = Math.max(slot - gap, 0.4);

  return (
    <div>
      <svg
        viewBox={`0 0 ${width} ${height}`}
        preserveAspectRatio="none"
        style={{ width: "100%", height: 180, display: "block" }}
        role="img"
        aria-label={`Cost by ${granularity}`}
      >
        {buckets.map((bucket, index) => {
          const value = values[index];
          // A zero-height rectangle is invisible; a bucket with real but tiny
          // spend must still be distinguishable from one with none.
          const ratio = peak > 0 ? value / peak : 0;
          const barHeight = value > 0 ? Math.max(ratio * height, 0.4) : 0;
          const unpriced = bucket.totals.unknown_spans > 0;

          // One string, not two children. React refuses to render an array
          // into a <title> — "Browsers treat all child Nodes of <title> tags as
          // Text content" — and the result is a silently empty tooltip rather
          // than an error, so every bar loses its label and nothing looks
          // broken until you hover one.
          const label =
            `${shortDate(bucket.start, granularity)} — ${usd(bucket.totals.cost_usd)}` +
            (unpriced ? ` (${bucket.totals.unknown_spans} unpriced)` : "");

          return (
            <rect
              key={bucket.start}
              x={index * slot}
              y={height - barHeight}
              width={barWidth}
              height={barHeight}
              fill={unpriced ? "var(--warn)" : "var(--accent)"}
              opacity={0.8}
            >
              <title>{label}</title>
            </rect>
          );
        })}
      </svg>

      <div style={{ display: "flex", justifyContent: "space-between", color: "var(--muted)", fontSize: 12, marginTop: 6 }}>
        <span>{shortDate(buckets[0].start, granularity)}</span>
        <span>peak {usd(String(peak))} · times UTC</span>
        <span>{shortDate(buckets[buckets.length - 1].start, granularity)}</span>
      </div>
    </div>
  );
}
