DELETE FROM prices WHERE id IN (
  'openai-gpt-4o-2024-08-06',
  'openai-gpt-4o-mini',
  'anthropic-claude-sonnet-4',
  'anthropic-claude-haiku-3-5',
  'bedrock-claude-sonnet-4'
);
