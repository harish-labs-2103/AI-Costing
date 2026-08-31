import "server-only";

import type {
  BreakdownResponse,
  Problem,
  QualityDimension,
  QualityResponse,
  QueryParams,
  ScoreNamesResponse,
  SummaryResponse,
  TimeseriesResponse,
} from "./types";

// The client is server-only. The query API key never reaches the browser:
// a key in client JavaScript is a credential handed to every visitor, and it
// reads the whole tenant's cost data.

const BASE_URL = process.env.AICOST_API_URL ?? "http://localhost:18081";
const API_KEY = process.env.AICOST_API_KEY ?? "";

export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly problem: Problem | null,
    message: string,
  ) {
    super(message);
    this.name = "ApiError";
  }

  /** The id to quote when reporting a failure. */
  get requestId(): string | undefined {
    return this.problem?.request_id;
  }
}

function toSearchParams(params: QueryParams): URLSearchParams {
  const search = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (value === undefined || value === null) continue;
    if (Array.isArray(value)) {
      // Repeated parameters rather than comma-joined: the API accepts both,
      // and repetition survives values that contain a comma.
      for (const item of value) search.append(key, String(item));
      continue;
    }
    search.set(key, String(value));
  }
  return search;
}

async function get<T>(path: string, params: QueryParams): Promise<T> {
  const url = `${BASE_URL}${path}?${toSearchParams(params).toString()}`;

  const response = await fetch(url, {
    headers: API_KEY ? { Authorization: `Bearer ${API_KEY}` } : {},
    // Cost data is append-only and arrives continuously; a short revalidation
    // window keeps the dashboard cheap without making it look frozen.
    next: { revalidate: 30 },
  });

  if (!response.ok) {
    let problem: Problem | null = null;
    try {
      problem = (await response.json()) as Problem;
    } catch {
      problem = null;
    }
    throw new ApiError(
      response.status,
      problem,
      problem?.detail ?? problem?.title ?? `request failed with ${response.status}`,
    );
  }

  return (await response.json()) as T;
}

export function getSummary(params: QueryParams = {}): Promise<SummaryResponse> {
  return get<SummaryResponse>("/v1/costs/summary", params);
}

export function getTimeseries(params: QueryParams = {}): Promise<TimeseriesResponse> {
  return get<TimeseriesResponse>("/v1/costs/timeseries", params);
}

export function getBreakdown(params: QueryParams): Promise<BreakdownResponse> {
  return get<BreakdownResponse>("/v1/costs/breakdown", params);
}

export interface QualityParams extends QueryParams {
  name: string;
  group_by?: QualityDimension[];
}

export function getQuality(params: QualityParams): Promise<QualityResponse> {
  return get<QualityResponse>("/v1/quality/breakdown", params);
}

export function getScoreNames(params: QueryParams = {}): Promise<ScoreNamesResponse> {
  return get<ScoreNamesResponse>("/v1/quality/names", params);
}
