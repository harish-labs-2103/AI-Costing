// Types for the query API.
//
// These mirror api/openapi/v1/query.yaml, which is the source of truth. Run
// `npm run generate:api` to regenerate lib/api/schema.ts from the spec and
// diff it against this file when the contract changes.
//
// Money arrives as a string. JSON numbers are IEEE-754 doubles in every
// browser and lose integer precision past 2^53 — about $9,007,199 in
// nanodollars, which a large tenant's monthly total reaches. Parse with
// BigInt, or display cost_usd, but never JSON.parse it into a number.

export type Granularity = "hour" | "day" | "month";

export type Dimension =
  | "provider"
  | "model"
  | "operation"
  | "agent"
  | "workflow"
  | "customer"
  | "environment"
  | "confidence";

export type Confidence = "exact" | "estimated" | "incomplete" | "unknown";

export interface Totals {
  spans: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  /** Integer nanodollars, as a string. See the note above. */
  cost_nanos: string;
  /** The same amount as a fixed-point decimal, for display. */
  cost_usd: string;
  /** Calls that could not be priced. Never folded into the total. */
  unknown_spans: number;
}

export interface SummaryResponse {
  from: string;
  to: string;
  totals: Totals;
}

export interface Bucket {
  start: string;
  totals: Totals;
}

export interface TimeseriesResponse {
  granularity: Granularity;
  buckets: Bucket[];
}

export interface Group {
  key: Partial<Record<Dimension, string>>;
  totals: Totals;
}

export interface BreakdownResponse {
  groups: Group[];
}

export type QualityDimension =
  | "model"
  | "provider"
  | "agent"
  | "workflow"
  | "customer"
  | "environment";

export interface QualityGroup {
  key: string;
  scored_spans: number;
  mean_score: number;
  min_score: number;
  max_score: number;
  /** Integer nanodollars, as a string. */
  cost_nanos: string;
  cost_usd: string;
  input_tokens: number;
  output_tokens: number;
  /**
   * What a point of quality costs on this group. Absent when the mean score is
   * not positive — that is a question the data cannot answer, and the API
   * omits it rather than sending a zero or an infinity to sort by.
   */
  cost_per_point_nanos?: string;
  cost_per_point_usd?: string;
}

export interface QualityResponse {
  name: string;
  group_by: QualityDimension;
  groups: QualityGroup[];
}

export interface ScoreName {
  name: string;
  kind: "numeric" | "boolean" | "categorical";
  /**
   * Whether a mean over this score means anything. Categorical scores are not
   * averageable: the mean of "approved" and "refused" is not a number, and
   * rendering it as 0.0% would report a model as having scored zero when
   * nothing was measured on that scale.
   */
  averageable: boolean;
}

export interface ScoreNamesResponse {
  names: ScoreName[];
}

/** RFC 7807 problem detail. One error shape for the whole API. */
export interface Problem {
  type: string;
  title: string;
  status: number;
  detail?: string;
  instance?: string;
  request_id?: string;
  errors?: Record<string, string>;
}

export interface QueryParams {
  from?: string;
  to?: string;
  granularity?: Granularity;
  group_by?: Dimension[];
  provider?: string[];
  model?: string[];
  agent?: string[];
  workflow?: string[];
  customer?: string[];
  environment?: string[];
  confidence?: Confidence[];
  limit?: number;
}
