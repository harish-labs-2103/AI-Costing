import { ApiError, getBreakdown, getSummary, getTimeseries } from "@/lib/api/client";
import { rangeFor } from "@/lib/format";
import type { Granularity } from "@/lib/api/types";
import { BreakdownTable } from "@/components/BreakdownTable";
import { CostChart } from "@/components/CostChart";
import { SummaryCards } from "@/components/SummaryCards";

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
  searchParams: Promise<{ range?: string }>;
}) {
  const params = await searchParams;
  const key = params.range && params.range in RANGES ? params.range : "7d";
  const range = RANGES[key];
  const { from, to } = rangeFor(range.days);

  let data;
  try {
    // Four queries in parallel. They hit the same pre-aggregated rollup, so
    // the cost of asking for all four at once is close to the cost of one.
    const [summary, timeseries, byModel, byAgent, byCustomer] = await Promise.all([
      getSummary({ from, to }),
      getTimeseries({ from, to, granularity: range.granularity }),
      getBreakdown({ from, to, group_by: ["model"], limit: 10 }),
      getBreakdown({ from, to, group_by: ["agent"], limit: 10 }),
      getBreakdown({ from, to, group_by: ["customer"], limit: 10 }),
    ]);
    data = { summary, timeseries, byModel, byAgent, byCustomer };
  } catch (error) {
    return <Failure error={error} />;
  }

  return (
    <>
      <header className="top">
        <div>
          <h1>AI spend</h1>
          <div className="sub">
            {new Date(data.summary.from).toLocaleString()} — {new Date(data.summary.to).toLocaleString()}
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
