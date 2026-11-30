-- 音频题目支持：扩展模型调用槽位，记录音频摘要并保存按缓存范围隔离的音频逐字转写缓存。
ALTER TABLE tiku.model_calls DROP CONSTRAINT IF EXISTS model_calls_slot_check;
ALTER TABLE tiku.model_calls ADD CONSTRAINT model_calls_slot_check CHECK (slot IN ('answer', 'caption', 'transcribe'));

ALTER TABLE tiku.cache_entries
    ADD COLUMN IF NOT EXISTS audios_digest text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS audio_digests text[] NOT NULL DEFAULT '{}';

CREATE TABLE IF NOT EXISTS tiku.audio_transcriptions (
    id uuid PRIMARY KEY,
    cache_key text NOT NULL CHECK (length(cache_key) = 64),
    scope text NOT NULL CHECK (scope IN ('user', 'shared')),
    scope_key_hash text NOT NULL,
    audio_digest text NOT NULL CHECK (length(audio_digest) = 64),
    model_id text NOT NULL,
    prompt_version text NOT NULL,
    transcript text NOT NULL CHECK (length(btrim(transcript)) > 0),
    source_request_id text NOT NULL,
    expires_at timestamptz NOT NULL,
    invalidated_at timestamptz,
    invalidation_reason text,
    invalidated_by text,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS audio_transcriptions_active_key_idx
    ON tiku.audio_transcriptions (cache_key) WHERE invalidated_at IS NULL;
CREATE INDEX IF NOT EXISTS audio_transcriptions_expired_idx
    ON tiku.audio_transcriptions (expires_at);
CREATE INDEX IF NOT EXISTS audio_transcriptions_audio_idx
    ON tiku.audio_transcriptions (scope, scope_key_hash, audio_digest) WHERE invalidated_at IS NULL;
