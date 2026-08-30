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

export function shortDate(iso: string, granularity: string): string {
  const date = new Date(iso);
  if (granularity === "hour") {
    return date.toLocaleTimeString("en-US", { hour: "numeric", hour12: true });
  }
  if (granularity === "month") {
    return date.toLocaleDateString("en-US", { month: "short", year: "numeric" });
  }
  return date.toLocaleDateString("en-US", { month: "short", day: "numeric" });
}

export function rangeFor(days: number): { from: string; to: string } {
  const to = new Date();
  const from = new Date(to.getTime() - days * 24 * 60 * 60 * 1000);
  return { from: from.toISOString(), to: to.toISOString() };
}
