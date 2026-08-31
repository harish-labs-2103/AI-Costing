import { count, score, tokens, usd, usdRate } from "@/lib/format";
import type { QualityGroup } from "@/lib/api/types";

/**
 * Cost and quality side by side.
 *
 * Ordered by cost per quality point, cheapest first, because that ordering is
 * the entire point: it answers "which model gives me the most quality per
 * dollar" directly rather than making the reader divide two other columns in
 * their head.
 *
 * Groups whose cost per point is undefined sort last and say so. A mean score
 * of zero makes the ratio meaningless, and rendering it as $0.00 or ∞ would
 * put a fabricated winner or loser at the top of a table people use to choose
 * a model.
 */
export function QualityTable({
  groups,
  scoreName,
  scoreKind,
  dimension,
}: {
  groups: QualityGroup[];
  scoreName: string;
  scoreKind?: string;
  dimension: string;
}) {
  if (groups.length === 0) {
    return <div className="empty">No spans have a “{scoreName}” score in this range.</div>;
  }

  const ranked = [...groups].sort((a, b) => {
    const left = a.cost_per_point_usd ? Number(a.cost_per_point_usd) : Infinity;
    const right = b.cost_per_point_usd ? Number(b.cost_per_point_usd) : Infinity;
    return left - right;
  });

  const best = ranked.find((g) => g.cost_per_point_usd)?.cost_per_point_usd;
  const bestValue = best ? Number(best) : 0;

  // A boolean score is stored as 1/0 precisely so its average is a pass rate.
  // Calling that column "mean" is true and unhelpful; naming it for what it
  // measures is what stops someone reading 100% as a score out of a hundred.
  const isRate = scoreKind === "boolean";
  const measureLabel = isRate ? `${scoreName} pass rate` : `mean ${scoreName}`;

  return (
    <table>
      <thead>
        <tr>
          <th style={{ width: "26%" }}>{dimension}</th>
          <th className="num">scored</th>
          <th className="num">{measureLabel}</th>
          <th style={{ width: "16%" }}>{isRate ? "" : "spread"}</th>
          <th className="num">cost</th>
          <th className="num">$ / quality point</th>
          <th className="num">vs best</th>
        </tr>
      </thead>
      <tbody>
        {ranked.map((g) => {
          const perPoint = g.cost_per_point_usd ? Number(g.cost_per_point_usd) : null;
          const ratio = perPoint && bestValue > 0 ? perPoint / bestValue : null;

          return (
            <tr key={g.key}>
              <td>{g.key || "(none)"}</td>
              <td className="num">{count(g.scored_spans)}</td>
              <td className="num">{score(g.mean_score)}</td>
              <td>
                {/* A pass rate has no meaningful spread: every underlying
                    value is 0 or 1, so the band is always either a point or
                    the whole width, and neither tells the reader anything. */}
                {isRate ? null : (
                  <ScoreSpread min={g.min_score} max={g.max_score} mean={g.mean_score} />
                )}
              </td>
              <td className="num">{usd(g.cost_usd)}</td>
              <td className="num">
                {g.cost_per_point_usd ? (
                  usdRate(g.cost_per_point_usd)
                ) : (
                  <span className="pill unknown" title="The mean score is not positive, so a ratio would be meaningless.">
                    undefined
                  </span>
                )}
              </td>
              <td className="num">
                {ratio === null ? "—" : ratio <= 1.001 ? <span className="pill best">best</span> : `${ratio.toFixed(1)}×`}
              </td>
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}

/**
 * The min–max band with the mean marked.
 *
 * A mean alone hides the case that matters: a model averaging 0.85 with a
 * floor of 0.2 fails badly some of the time, and that is not the same product
 * decision as one that never drops below 0.8.
 */
function ScoreSpread({ min, max, mean }: { min: number; max: number; mean: number }) {
  const clamp = (v: number) => Math.max(0, Math.min(1, v));
  const lo = clamp(min) * 100;
  const hi = clamp(max) * 100;
  const mid = clamp(mean) * 100;

  return (
    <div
      className="spread"
      title={`${(min * 100).toFixed(0)}% – ${(max * 100).toFixed(0)}%, mean ${(mean * 100).toFixed(1)}%`}
    >
      <div className="spread-band" style={{ left: `${lo}%`, width: `${Math.max(hi - lo, 1)}%` }} />
      <div className="spread-mean" style={{ left: `${mid}%` }} />
    </div>
  );
}
