-- CLI agents as profile formats: 'claude-cli' runs Claude Code and 'codex-cli'
-- runs Codex as the engine behind a role. Such a profile needs no API key (the
-- CLI then uses the login mounted into the container) and no base URL.
-- The idempotent schema carries the same constraint; this records the version.
ALTER TABLE llm_profiles DROP CONSTRAINT IF EXISTS llm_profiles_format_check;
ALTER TABLE llm_profiles ADD CONSTRAINT llm_profiles_format_check
    CHECK (format IN ('openai','anthropic','openai-responses','ollama','bedrock-gateway','claude-cli','codex-cli'));
