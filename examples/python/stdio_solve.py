"""Python 通过 stdio NDJSON 子进程接入 ByebyeOCS-Tiku L1 无状态内核的最小示例。

前提：已通过 `go build -o tiku-bridge ./cmd/tiku-bridge` 构建桥接程序，
或在环境变量 TIKU_BRIDGE_BIN 中指定可执行文件路径。
"""

import json
import os
import subprocess
import sys


def main() -> None:
    bridge_bin = os.environ.get("TIKU_BRIDGE_BIN", "./tiku-bridge")
    proc = subprocess.Popen(
        [bridge_bin, "stdio", "--network-policy", "client_system"],
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        text=True,
        encoding="utf-8",
    )
    assert proc.stdin is not None and proc.stdout is not None

    def invoke(call_id: str, method: str, payload: dict | None = None) -> dict:
        envelope = {"api_version": "v1", "call_id": call_id, "method": method}
        if payload is not None:
            envelope["payload"] = payload
        proc.stdin.write(json.dumps(envelope, ensure_ascii=False) + "\n")
        proc.stdin.flush()
        line = proc.stdout.readline()
        if not line:
            raise RuntimeError("tiku-bridge 已关闭输出流")
        return json.loads(line)

    try:
        meta = invoke("c-meta", "meta.info")
        print("Meta:", json.dumps(meta, ensure_ascii=False))

        keys = invoke(
            "c-keys",
            "question.cache_keys",
            {
                "question": {
                    "title": "世界卫生组织的英文缩写是？",
                    "options": "A. WHO\nB. WTO",
                    "type": "single",
                },
                "target": {
                    "id": "default-text",
                    "protocol": "openai-chat",
                    "base_url": "https://models.example.com/v1",
                    "api_key": "<API_KEY>",
                    "model": "gpt-4o",
                    "max_output_tokens": 1024,
                },
                "cache_scope": "user",
                "cache_scope_key": "python-user-0001",
                "budget": {"max_output_tokens": 256},
                "cache_policy": {"allow": True, "ttl_days": 7},
            },
        )
        print("CacheKeys:", json.dumps(keys, ensure_ascii=False))
    finally:
        proc.stdin.close()
        proc.stdout.close()
        proc.wait(timeout=5)


if __name__ == "__main__":
    try:
        main()
    except Exception as exc:
        print(f"运行失败: {exc}", file=sys.stderr)
        sys.exit(1)
