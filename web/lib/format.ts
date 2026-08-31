// Display formatting.
//
// Nothing here does arithmetic on money. Amounts arrive from the API already
// summed by ClickHouse and are only ever rendered; a dashboard that adds up
// figures itself is a second implementation of the cost model, and it is the
// one that will eventually disagree with the invoice.

export function usd(costUsd: string): string {
  const value = Number(costUsd);
  if (!Number.isFinite(value)) return "—";

  // Sub-cent spend is normal for a single model call and rounding it to $0.00
  // makes a real number look like nothing.
  const digits = value > 0 && value < 0.01 ? 4 : 2;
  return value.toLocaleString("en-US", {
    style: "currency",
    currency: "USD",
    minimumFractionDigits: digits,
    maximumFractionDigits: digits,
  });
}

/**
 * A per-unit rate, which is routinely far below a cent.
 *
 * Separate from usd() because rounding $0.00049664 to $0.00 turns the whole
 * point of a cost-per-quality-point column into a row of zeros.
 */
export function usdRate(costUsd: string): string {
  const value = Number(costUsd);
  if (!Number.isFinite(value)) return "—";
  if (value === 0) return "$0";

  const digits = value < 0.001 ? 8 : value < 1 ? 5 : 2;
  return `$${value.toFixed(digits)}`;
}

/** A 0..1 score as a percentage, or a raw number when it is on another scale. */
export function score(value: number): string {
  if (!Number.isFinite(value)) return "—";
  if (value >= 0 && value <= 1) return `${(value * 100).toFixed(1)}%`;
  return value.toFixed(2);
}

/** Exact comparison of two amounts, without going through a float. */
export function compareNanos(a: string, b: string): number {
  const left = BigInt(a);
  const right = BigInt(b);
  return left === right ? 0 : left > right ? 1 : -1;
}

export function tokens(count: number): string {
  if (count >= 1_000_000_000) return `${(count / 1_000_000_000).toFixed(1)}B`;
  if (count >= 1_000_000) return `${(count / 1_000_000).toFixed(1)}M`;
  if (count >= 1_000) return `${(count / 1_000).toFixed(1)}K`;
  return count.toLocaleString("en-US");
}

export function count(value: number): string {
  return value.toLocaleString("en-US");
}

// Everything below renders in UTC with a pinned locale, and both halves of that
// are load-bearing.
//
// Correctness first: ClickHouse buckets on a UTC column — `toStartOfDay(occurred_at)`
// — so a "day" here is a UTC day. Rendering that bucket in the viewer's local
// zone mislabels it. To someone in IST, the bucket starting 2026-08-30T00:00Z
// would read "Aug 30" while actually covering their Aug 30 05:30 to Aug 31 05:30,
// and the number under the label would not be the number for the day named.
//
// Hydration second: these components render on the server and again in the
// browser. The server runs UTC in a container and the viewer runs whatever they
// run, so an unpinned zone or locale produces two different strings for the same
// instant and React discards the server tree. Pinning both makes the output a
// pure function of the timestamp.
const UTC: Intl.DateTimeFormatOptions = { timeZone: "UTC" };

export function shortDate(iso: string, granularity: string): string {
  const date = new Date(iso);
  if (granularity === "hour") {
    return date.toLocaleTimeString("en-US", { ...UTC, hour: "numeric", hour12: true });
  }
  if (granularity === "month") {
    return date.toLocaleDateString("en-US", { ...UTC, month: "short", year: "numeric" });
  }
  return date.toLocaleDateString("en-US", { ...UTC, month: "short", day: "numeric" });
}

/** A full timestamp for the header. UTC, and labelled as such. */
export function fullDate(iso: string): string {
  return new Date(iso).toLocaleString("en-US", {
    ...UTC,
    year: "numeric",
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
  });
}

export function rangeFor(days: number): { from: string; to: string } {
  const to = new Date();
  const from = new Date(to.getTime() - days * 24 * 60 * 60 * 1000);
  return { from: from.toISOString(), to: to.toISOString() };
}
