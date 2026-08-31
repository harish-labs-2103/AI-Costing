import {
  ApiError,
  getBreakdown,
  getQuality,
  getScoreNames,
  getSummary,
  getTimeseries,
} from "@/lib/api/client";
import { fullDate, rangeFor } from "@/lib/format";
import type { Granularity, QualityResponse, ScoreName } from "@/lib/api/types";
import { BreakdownTable } from "@/components/BreakdownTable";
import { CostChart } from "@/components/CostChart";
import { QualityTable } from "@/components/QualityTable";
import { SummaryCards } from "@/components/SummaryCards";
import { UnpricedModels } from "@/components/UnpricedModels";

export const dynamic = "force-dynamic";

const RANGES: Record<string, { label: string; days: number; granularity: Granularity }> = {
  "24h": { label: "24 hours", days: 1, granularity: "hour" },
  "7d": { label: "7 days", days: 7, granularity: "day" },
  "30d": { label: "30 days", days: 30, granularity: "day" },
  "90d": { label: "90 days", days: 90, granularity: "day" },
};

export default async function Dashboard({
  searchParams,
}: {
  searchParams: Promise<{ range?: string; score?: string }>;
}) {
  const params = await searchParams;
  const key = params.range && params.range in RANGES ? params.range : "7d";
  const range = RANGES[key];
  const { from, to } = rangeFor(range.days);

  let data;
  try {
    // Four queries in parallel. They hit the same pre-aggregated rollup, so
    // the cost of asking for all four at once is close to the cost of one.
    const [summary, timeseries, byModel, byAgent, byCustomer, unpriced, scoreNames] =
      await Promise.all([
        getSummary({ from, to }),
        getTimeseries({ from, to, granularity: range.granularity }),
        getBreakdown({ from, to, group_by: ["model"], limit: 10 }),
        getBreakdown({ from, to, group_by: ["agent"], limit: 10 }),
        getBreakdown({ from, to, group_by: ["customer"], limit: 10 }),
        // Named separately from byModel: that one is every model, this one is
        // only what could not be costed, and the two answer different questions.
        getBreakdown({ from, to, group_by: ["model", "provider"], confidence: ["unknown"], limit: 10 }),
        getScoreNames({ from, to }),
      ]);

    // The quality query needs a score name, and which names exist is a
    // property of the tenant's own judges. Only averageable ones can be
    // charted — a categorical score has no mean — so the picker offers those
    // and the rest are listed as unavailable rather than silently dropped.
    const names = scoreNames.names;
    const averageable = names.filter((n) => n.averageable);
    const selectedScore =
      params.score && averageable.some((n) => n.name === params.score)
        ? params.score
        : averageable[0]?.name;
    const quality = selectedScore
      ? await getQuality({ from, to, name: selectedScore, group_by: ["model"], limit: 10 })
      : null;

    data = { summary, timeseries, byModel, byAgent, byCustomer, unpriced, names, selectedScore, quality };
  } catch (error) {
    return <Failure error={error} />;
  }

  return (
    <>
      <header className="top">
        <div>
          <h1>AI spend</h1>
          <div className="sub">
            {fullDate(data.summary.from)} — {fullDate(data.summary.to)} UTC
          </div>
        </div>
        <nav className="ranges">
          {Object.entries(RANGES).map(([id, spec]) => (
            <a key={id} href={`/?range=${id}`} data-active={id === key}>
              {spec.label}
            </a>
          ))}
        </nav>
      </header>

      <SummaryCards totals={data.summary.totals} />

      <section className="panel">
        <h2>
          Cost over time
          <span className="hint">amber bars contain calls that could not be priced</span>
        </h2>
        <CostChart buckets={data.timeseries.buckets} granularity={data.timeseries.granularity} />
      </section>

      <UnpricedModels groups={data.unpriced.groups} />

      <QualitySection
        names={data.names}
        selected={data.selectedScore}
        quality={data.quality}
        rangeKey={key}
      />

      <BreakdownTable
        title="By model"
        hint="priced against the response model, which is what the provider bills"
        dimension="model"
        groups={data.byModel.groups}
      />

      <BreakdownTable
        title="By agent"
        dimension="agent"
        groups={data.byAgent.groups}
        emptyLabel="(no agent attributed)"
      />

      <BreakdownTable
        title="By customer"
        hint="cost of goods sold, per end customer"
        dimension="customer"
        groups={data.byCustomer.groups}
        emptyLabel="(no customer attributed)"
      />
    </>
  );
}

/**
 * Cost against quality.
 *
 * Rendered even when there are no scores, with an explanation, rather than
 * hidden. A customer who has never posted a score cannot discover the feature
 * from an absent panel, and this is the view the product is ultimately for.
 */
function QualitySection({
  names,
  selected,
  quality,
  rangeKey,
}: {
  names: ScoreName[];
  selected?: string;
  quality: QualityResponse | null;
  rangeKey: string;
}) {
  const averageable = names.filter((n) => n.averageable);
  const labels = names.filter((n) => !n.averageable);

  return (
    <section className="panel">
      <div className="panel-head">
        <h2>
          Cost vs quality
          <span className="hint">cheapest quality first</span>
        </h2>
        {averageable.length > 1 ? (
          <nav className="scores">
            <span className="label">score</span>
            {averageable.map((n) => (
              <a
                key={n.name}
                href={`/?range=${rangeKey}&score=${encodeURIComponent(n.name)}`}
                data-active={n.name === selected}
              >
                {n.name}
              </a>
            ))}
          </nav>
        ) : null}
      </div>

      {quality && selected ? (
        <QualityTable
          groups={quality.groups}
          scoreName={selected}
          scoreKind={names.find((n) => n.name === selected)?.kind}
          dimension="model"
        />
      ) : names.length > 0 ? (
        <div className="empty">
          The scores recorded so far are all categorical, and a category has no mean. Record a
          numeric or boolean score to compare cost against quality.
        </div>
      ) : (
        <div className="empty">
          No quality scores recorded yet. Attach one in-request with{" "}
          <code>aicost.score(&quot;helpfulness&quot;, 0.82)</code>, or post one afterwards to{" "}
          <code>POST /v1/scores</code> — a judge, a human rating, a nightly suite.
        </div>
      )}

      {labels.length > 0 ? (
        <p className="hint" style={{ marginTop: 12, marginBottom: 0 }}>
          Also recorded, not chartable here because a category has no mean:{" "}
          {labels.map((n) => n.name).join(", ")}.
        </p>
      ) : null}
    </section>
  );
}

/**
 * The dashboard is useless without the API, so the failure is stated plainly
 * with the request id rather than dressed up as an empty state. An empty chart
 * where an error belongs reads as "you have spent nothing", which is the most
 * expensive possible thing for this product to say incorrectly.
 */
function Failure({ error }: { error: unknown }) {
  const api = error instanceof ApiError ? error : null;
  return (
    <div className="error">
      <strong>Could not load cost data.</strong>
      <p style={{ margin: "8px 0 0", color: "var(--muted)" }}>
        {api?.status === 401 || api?.status === 403
          ? "The dashboard's API key was rejected. Check AICOST_API_KEY has the query scope."
          : api?.message ?? "The query API did not respond."}
      </p>
      {api?.requestId ? (
        <p style={{ margin: "8px 0 0" }}>
          <code>request id {api.requestId}</code>
        </p>
      ) : null}
    </div>
  );
}
