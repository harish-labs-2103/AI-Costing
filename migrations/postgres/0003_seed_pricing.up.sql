-- Reference data, not schema: a rate card the local stack can start with so
-- `make dev` produces real costs instead of ErrPriceNotFound on every span.
--
-- Rates are nanodollars per million tokens. ON CONFLICT DO NOTHING keeps this
-- migration replayable and keeps it from stomping rates a deployment has
-- already corrected.

INSERT INTO prices (id, provider, model, region, rates, effective_from, source) VALUES
  ('openai-gpt-4o-2024-08-06', 'openai', 'gpt-4o-2024-08-06', '',
   '{"input": 2500000000, "output": 10000000000, "cache_read": 1250000000}',
   '2024-08-06T00:00:00Z', 'openai.com/api/pricing'),

  ('openai-gpt-4o-mini', 'openai', 'gpt-4o-mini-2024-07-18', '',
   '{"input": 150000000, "output": 600000000, "cache_read": 75000000}',
   '2024-07-18T00:00:00Z', 'openai.com/api/pricing'),

  ('anthropic-claude-sonnet-4', 'anthropic', 'claude-sonnet-4-20250514', '',
   '{"input": 3000000000, "output": 15000000000, "cache_read": 300000000, "cache_write": 3750000000}',
   '2025-05-14T00:00:00Z', 'anthropic.com/pricing'),

  ('anthropic-claude-haiku-3-5', 'anthropic', 'claude-3-5-haiku-20241022', '',
   '{"input": 800000000, "output": 4000000000, "cache_read": 80000000, "cache_write": 1000000000}',
   '2024-10-22T00:00:00Z', 'anthropic.com/pricing'),

  ('bedrock-claude-sonnet-4', 'aws.bedrock', 'anthropic.claude-sonnet-4-20250514-v1:0', '',
   '{"input": 3000000000, "output": 15000000000, "cache_read": 300000000, "cache_write": 3750000000}',
   '2025-05-14T00:00:00Z', 'aws.amazon.com/bedrock/pricing')
ON CONFLICT (id) DO NOTHING;
