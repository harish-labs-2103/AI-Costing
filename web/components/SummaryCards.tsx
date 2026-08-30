import { count, tokens, usd } from "@/lib/format";
import type { Totals } from "@/lib/api/types";

/**
 * The headline numbers.
 *
 * `unknown_spans` is shown beside the total rather than hidden, and it is
 * styled as a warning when non-zero. A cost figure that quietly excludes the
 * calls it could not price is the one a customer eventually fails to reconcile
 * against their provider invoice, and that failure costs more trust than an
 * openly incomplete number ever would.
 */
export function SummaryCards({ totals }: { totals: Totals }) {
  const unpriced = totals.unknown_spans;
  const cacheTokens = totals.cache_read_tokens + totals.cache_write_tokens;

  return (
    <div className="cards">
      <div className="card">
        <div className="label">Total cost</div>
        <div className="value">{usd(totals.cost_usd)}</div>
        {unpriced > 0 ? (
          <div className="note warn">
            {count(unpriced)} call{unpriced === 1 ? "" : "s"} could not be priced
          </div>
        ) : (
          <div className="note">All calls priced</div>
        )}
      </div>

      <div className="card">
        <div className="label">Calls</div>
        <div className="value">{count(totals.spans)}</div>
        <div className="note">Model invocations</div>
      </div>

      <div className="card">
        <div className="label">Input tokens</div>
        <div className="value">{tokens(totals.input_tokens)}</div>
        <div className="note">Uncached only</div>
      </div>

      <div className="card">
        <div className="label">Output tokens</div>
        <div className="value">{tokens(totals.output_tokens)}</div>
        <div className="note">Reasoning included</div>
      </div>

      <div className="card">
        <div className="label">Cached tokens</div>
        <div className="value">{tokens(cacheTokens)}</div>
        <div className="note">
          {tokens(totals.cache_read_tokens)} read · {tokens(totals.cache_write_tokens)} written
        </div>
      </div>
    </div>
  );
}
