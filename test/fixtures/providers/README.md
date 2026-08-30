# Recorded provider responses

Real responses, captured once and committed. Content is redacted; token counts,
field names and structure are untouched — those are the whole point.

Two rules:

1. **Never hand-edit the token counts.** A fixture with adjusted numbers proves
   the code agrees with the person who edited it, not with the provider.
2. **Every mispricing gets a fixture.** When a provider changes a response
   shape and a customer's dashboard drifts from their invoice, the recording
   that reproduces it is added here and the golden case goes in
   `internal/cost/testdata/`. That pair is what stops the same class of bug
   returning eighteen months later when nobody remembers it.

`internal/cost/testdata/` holds the priced golden cases — a recording plus the
rate card in force plus the exact expected total. These files are the raw
material for those.
