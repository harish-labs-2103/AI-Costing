import { compareNanos, count, tokens, usd } from "@/lib/format";
import type { Dimension, Group } from "@/lib/api/types";

/**
 * A cost breakdown by one dimension.
 *
 * Rows arrive from the API already ordered by cost. The share bar is computed
 * from the largest row rather than from a sum this component calculates:
 * summing here would be a second, client-side implementation of the total, and
 * it would drift from the server's the first time a filter changed.
 */
export function BreakdownTable({
  title,
  hint,
  dimension,
  groups,
  emptyLabel = "(unattributed)",
}: {
  title: string;
  hint?: string;
  dimension: Dimension;
  groups: Group[];
  emptyLabel?: string;
}) {
  if (groups.length === 0) {
    return (
      <section className="panel">
        <h2>{title}</h2>
        <div className="empty">Nothing to show yet.</div>
      </section>
    );
  }

  const largest = groups.reduce(
    (max, group) => (compareNanos(group.totals.cost_nanos, max) > 0 ? group.totals.cost_nanos : max),
    "0",
  );
  const largestValue = Number(largest) || 1;

  return (
    <section className="panel">
      <h2>
        {title}
        {hint ? <span className="hint">{hint}</span> : null}
      </h2>
      <table>
        <thead>
          <tr>
            <th style={{ width: "34%" }}>{dimension}</th>
            <th style={{ width: "18%" }}>Share</th>
            <th className="num">Cost</th>
            <th className="num">Calls</th>
            <th className="num">Input</th>
            <th className="num">Output</th>
          </tr>
        </thead>
        <tbody>
          {groups.map((group, index) => {
            const label = group.key[dimension] || emptyLabel;
            const share = (Number(group.totals.cost_nanos) / largestValue) * 100;
            return (
              <tr key={`${label}-${index}`}>
                <td>
                  {label}
                  {group.totals.unknown_spans > 0 ? (
                    <span className="pill unknown" style={{ marginLeft: 8 }}>
                      {count(group.totals.unknown_spans)} unpriced
                    </span>
                  ) : null}
                </td>
                <td>
                  <div className="bar" style={{ width: `${Math.max(share, 2)}%` }} />
                </td>
                <td className="num">{usd(group.totals.cost_usd)}</td>
                <td className="num">{count(group.totals.spans)}</td>
                <td className="num">{tokens(group.totals.input_tokens)}</td>
                <td className="num">{tokens(group.totals.output_tokens)}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </section>
  );
}
