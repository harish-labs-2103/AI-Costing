# Dashboard

Next.js App Router. Server components only — the query API key stays in the
server process and is never shipped to the browser.

```bash
cp .env.example .env.local
npm install
npm run dev
```

`lib/api/types.ts` mirrors `api/openapi/v1/query.yaml`, which is the source of
truth. `npm run generate:api` regenerates `lib/api/schema.ts` from the spec;
diff it against `types.ts` when the contract changes.

Money arrives from the API as a string and is only ever rendered here. Parsing
`cost_nanos` into a JavaScript number loses precision past 2^53 — about
$9,007,199 — and no arithmetic on money happens in this app: every figure shown
was summed by ClickHouse.
