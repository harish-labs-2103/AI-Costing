import { count, tokens } from "@/lib/format";
import type { Group } from "@/lib/api/types";

/**
 * Models the platform saw but could not price.
 *
 * Shown only when there are any, and shown prominently when there are: an
 * unpriced model means the headline total is missing that spend, and a
 * customer who does not know which model is missing cannot fix it. The tokens
 * are recorded, so publishing a rate reprices these without re-sending
 * anything.
 */
export function UnpricedModels({ groups }: { groups: Group[] }) {
  const unpriced = groups.filter((g) => g.totals.unknown_spans > 0);
  if (unpriced.length === 0) return null;

  return (
    <section className="panel warn-panel">
      <h2>
        Unpriced models
        <span className="hint">
          these calls are counted but not costed, so the totals above exclude them
        </span>
      </h2>
      <table>
        <thead>
          <tr>
            <th style={{ width: "40%" }}>model</th>
            <th className="num">calls</th>
            <th className="num">input</th>
            <th className="num">output</th>
          </tr>
        </thead>
        <tbody>
          {unpriced.map((g) => (
            // Keyed on both dimensions the query grouped by. The same model
            // served by two providers is two rows, and keying on the model
            // alone silently collapses them in React's reconciliation.
            <tr key={`${g.key.provider ?? ""}/${g.key.model ?? ""}`}>
              <td>
                {g.key.model || "(no model reported)"}
                {g.key.provider ? <span className="pill" style={{ marginLeft: 8 }}>{g.key.provider}</span> : null}
              </td>
              <td className="num">{count(g.totals.unknown_spans)}</td>
              <td className="num">{tokens(g.totals.input_tokens)}</td>
              <td className="num">{tokens(g.totals.output_tokens)}</td>
            </tr>
          ))}
        </tbody>
      </table>
      <p className="hint" style={{ marginTop: 12, marginBottom: 0 }}>
        Publish a rate with <code>POST /v1/pricing</code> using an admin key. Token counts are
        already stored, so these calls are repriced on the next span without re-sending anything.
      </p>
    </section>
  );
}
