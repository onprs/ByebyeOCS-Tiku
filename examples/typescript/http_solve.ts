/**
 * TypeScript / Node.js 通过 HTTP Sidecar 调用 L1 无状态双模闭环的最小示例。
 *
 * 启动 Sidecar：
 *   TIKU_TOKEN="dev-token" ./tiku-bridge serve --listen 127.0.0.1:18093 --token-env TIKU_TOKEN
 */

interface EnvelopeResponse<T = unknown> {
  api_version: string;
  call_id?: string;
  ok: boolean;
  data?: T;
  error?: {
    code: string;
    message: string;
    http_status: number;
    retryable: boolean;
    details?: Record<string, unknown>;
  };
  meta: { latency_ms: number };
}

const baseUrl = process.env.TIKU_BRIDGE_URL ?? "http://127.0.0.1:18093";
const token = process.env.TIKU_TOKEN ?? "";

async function postJSON<T>(path: string, body: unknown, callId: string): Promise<EnvelopeResponse<T>> {
  const headers: Record<string, string> = {
    "Content-Type": "application/json",
    "X-Call-ID": callId,
  };
  if (token) {
    headers["Authorization"] = `Bearer ${token}`;
  }
  const resp = await fetch(`${baseUrl}${path}`, {
    method: "POST",
    headers,
    body: JSON.stringify(body),
  });
  return (await resp.json()) as EnvelopeResponse<T>;
}

async function main() {
  const question = {
    title: "世界卫生组织的英文缩写是？",
    options: "A. WHO\nB. WTO",
    type: "single",
  };
  const target = {
    id: "default-text",
    protocol: "openai-chat",
    base_url: "https://models.example.com/v1",
    api_key: process.env.OPENAI_API_KEY ?? "<API_KEY>",
    model: "gpt-4o",
    max_output_tokens: 1024,
  };

  // 1. 先计算确定性缓存键，宿主可在自有数据库（Prisma / PostgreSQL / Redis）查询精确缓存
  const keysResp = await postJSON("/v1/questions/cache-keys", {
    question,
    target,
    cache_scope: "user",
    cache_scope_key: "ts-user-0001",
    budget: { max_output_tokens: 256 },
    cache_policy: { allow: true, ttl_days: 7 },
  }, "ts-keys-1");
  console.log("cache-keys:", JSON.stringify(keysResp, null, 2));

  // 2. 缓存未命中时发起无状态求解（可传入宿主已命中的 precomputed_transcripts）
  if (process.env.OPENAI_API_KEY) {
    const solveResp = await postJSON("/v1/solve", {
      request_id: "req-ts-0001",
      question,
      target,
      cache_scope: "user",
      cache_scope_key: "ts-user-0001",
      budget: { max_output_tokens: 256 },
      cache_policy: { allow: true, ttl_days: 7 },
      precomputed_transcripts: {},
    }, "ts-solve-1");
    console.log("solve:", JSON.stringify(solveResp, null, 2));
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
