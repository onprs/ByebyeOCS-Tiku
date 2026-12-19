"""跨语言契约一致性、tiku-bridge stdio 与 C-ABI ctypes 自动化验收测试。

仅依赖 Python 3 标准库，可在 Linux / macOS / Windows 上直接运行：
  python3 tests/crosslang/test_conformance.py
可选环境变量：
  TIKU_BRIDGE_BIN  指向编译好的 tiku-bridge 可执行文件，启用 stdio 端到端校验
  TIKU_CABI_LIB    指向编译好的 libtiku.so / .dylib / .dll，启用 ctypes C-ABI 端到端校验
"""

from __future__ import annotations

import base64
import ctypes
import hashlib
import html
import json
import os
import re
import subprocess
import unittest
from pathlib import Path

ROOT_DIR = Path(__file__).resolve().parents[2]
SPEC_DIR = ROOT_DIR / "spec" / "v1"


def sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def hash_str(text: str) -> str:
    return sha256_hex(text.encode("utf-8"))


def canonical_hash(fields: list[str]) -> str:
    h = hashlib.sha256()
    for field in fields:
        fb = field.encode("utf-8")
        h.update(f"{len(fb)}:".encode("ascii") + fb + b"\n")
    return h.hexdigest()


def canonical_text(value: str) -> str:
    value = html.unescape(re.sub(r"<[^>]+>", " ", value))
    value = value.replace("\u00a0", " ")
    return re.sub(r"\s+", " ", value).strip()


def canonical_options(value: str) -> str:
    value = value.replace("\r\n", "\n").replace("\r", "\n")
    lines = [line.strip().rstrip(" ") for line in value.split("\n")]
    return "\n".join(lines).strip()


def decode_data_url(raw: str) -> bytes:
    _, encoded = raw.split(",", 1)
    return base64.b64decode(encoded.strip())


def images_digest(raw_images: list[str]) -> str:
    h = hashlib.sha256()
    for idx, raw in enumerate(raw_images, start=1):
        data = decode_data_url(raw)
        h.update(f"image:{idx}:{len(data)}:".encode("ascii") + data + b"\x00")
    return h.hexdigest()


def audios_digest(raw_audios: list[str]) -> tuple[str, list[str]]:
    if not raw_audios:
        return "", []
    h = hashlib.sha256()
    digests: list[str] = []
    for idx, raw in enumerate(raw_audios, start=1):
        data = decode_data_url(raw)
        digests.append(sha256_hex(data))
        h.update(f"audio:{idx}:{len(data)}:".encode("ascii") + data + b"\x00")
    return h.hexdigest(), digests


def config_digest_v2(target: dict, caption: dict | None, audio: dict | None) -> str:
    fields = ["tiku-config-v2"]
    for slot_name, slot in (("model", target), ("caption", caption), ("audio", audio)):
        if slot is None:
            fields.append(f"{slot_name}:absent")
        else:
            fields.extend(
                [
                    f"{slot_name}:present",
                    slot.get("protocol", ""),
                    slot.get("vendor", ""),
                    slot.get("base_url", ""),
                    slot.get("model", ""),
                    hash_str(slot.get("api_key", "")),
                    "true" if slot.get("vision", False) else "false",
                    "true" if slot.get("audio", False) else "false",
                    str(slot.get("max_output_tokens", 0)),
                ]
            )
    return canonical_hash(fields)


def request_fingerprint_v2(idem_key: str, req: dict) -> str:
    q = req["question"]
    budget = req.get("budget") or {}
    policy = req.get("cache_policy")
    images = q.get("images") or []
    audios = q.get("audios") or []
    image_inputs = q.get("image_inputs") or []
    audio_inputs = q.get("audio_inputs") or []

    fields = [
        "tiku-fingerprint-v2",
        idem_key,
        req.get("request_id", ""),
        req.get("model_offering_id", ""),
        req.get("mode", ""),
        req.get("cache_scope", ""),
        req.get("cache_scope_key", ""),
        q.get("title", ""),
        q.get("options", ""),
        q.get("type", ""),
        str(budget.get("max_output_tokens", 0)),
        "present" if policy is not None else "absent",
        "true" if (policy and policy.get("allow")) else "false",
        str(policy.get("ttl_days", 0)) if policy is not None else "0",
        f"images:{len(images)}",
        *images,
        f"audios:{len(audios)}",
        *audios,
        f"image_inputs:{len(image_inputs)}",
    ]
    for item in image_inputs:
        fields.extend([item.get("kind", ""), item.get("mime", ""), item.get("path", ""), item.get("data", "")])
    fields.append(f"audio_inputs:{len(audio_inputs)}")
    for item in audio_inputs:
        fields.extend([item.get("kind", ""), item.get("mime", ""), item.get("path", ""), item.get("data", "")])
    return canonical_hash(fields)


class CrossLanguageConformanceTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        cls.vectors = json.loads((SPEC_DIR / "vectors" / "conformance_v1.json").read_text(encoding="utf-8"))

    def test_error_codes_parity_between_go_and_schema(self) -> None:
        go_src = (ROOT_DIR / "contract" / "errors.go").read_text(encoding="utf-8")
        go_codes = set(re.findall(r'Code[A-Za-z0-9]+\s*=\s*"([a-z0-9_]+)"', go_src))
        schema = json.loads((SPEC_DIR / "schema" / "error.schema.json").read_text(encoding="utf-8"))
        schema_codes = set(schema["properties"]["code"]["enum"])
        self.assertTrue(len(go_codes) > 30)
        self.assertEqual(go_codes, schema_codes, "Go 错误码枚举与 error.schema.json 必须完全一致")

    def test_all_json_schemas_valid(self) -> None:
        schema_files = sorted((SPEC_DIR / "schema").glob("*.json"))
        self.assertGreaterEqual(len(schema_files), 5)
        for path in schema_files:
            doc = json.loads(path.read_text(encoding="utf-8"))
            self.assertIn("$schema", doc, f"{path.name} 缺少 $schema")

    def test_independent_python_algorithms_match_vectors(self) -> None:
        for tc in self.vectors["canonical_text_cases"]:
            self.assertEqual(canonical_text(tc["input"]), tc["expected"])
        for tc in self.vectors["canonical_options_cases"]:
            self.assertEqual(canonical_options(tc["input"]), tc["expected"])

        for tc in self.vectors["cache_key_v2_cases"]:
            inp = tc["input"]
            exp = tc["expected"]
            q = inp["question"]
            target = inp["target"]
            scope = inp.get("cache_scope", "user") or "user"
            scope_hash = "shared" if scope == "shared" else hash_str(inp["cache_scope_key"])
            self.assertEqual(scope_hash, exp["scope_key_hash"], tc["name"])

            img_d = images_digest(q.get("images") or [])
            aud_d, aud_list = audios_digest(q.get("audios") or [])
            self.assertEqual(img_d, exp["images_digest"], tc["name"])
            self.assertEqual(aud_d, exp["audios_digest"], tc["name"])

            base_fields = [
                "tiku-exact-cache-v1",
                target["id"],
                "fork-p1",
                "fork-n1/choice-text-v2",
                scope,
                scope_hash,
                q.get("type") or "single",
                canonical_text(q["title"]),
                canonical_options(q.get("options", "")),
                img_d,
            ]
            if aud_d:
                base_fields.append("audios:" + aud_d)
            base_key = canonical_hash(base_fields)
            self.assertEqual(base_key, exp["base_cache_key"], tc["name"])

            cap_slot = inp.get("caption_slot") if (q.get("images") and not target.get("vision")) else None
            aud_slot = inp.get("audio_slot") if (q.get("audios") and not target.get("audio")) else None
            cfg_d = config_digest_v2(target, cap_slot, aud_slot)
            self.assertEqual(cfg_d, exp["config_digest"], tc["name"])

            budget = inp.get("budget", {}).get("max_output_tokens", 0)
            eff_budget = min(target.get("max_output_tokens", 32768), budget) if budget > 0 else target.get("max_output_tokens", 32768)
            ttl_days = inp["cache_policy"]["ttl_days"]
            exact_key = canonical_hash(["tiku-exact-key-v2", base_key, cfg_d, str(eff_budget), str(ttl_days)])
            self.assertEqual(exact_key, exp["exact_cache_key"], tc["name"])

            if aud_slot and aud_list:
                for idx, (digest, want_item) in enumerate(zip(aud_list, exp["audio_transcription_keys"]), start=1):
                    tr_key = canonical_hash(
                        [
                            "tiku-audio-transcribe-v2",
                            scope,
                            scope_hash,
                            digest,
                            aud_slot["protocol"],
                            aud_slot.get("vendor", ""),
                            aud_slot["base_url"],
                            aud_slot["model"],
                            hash_str(aud_slot.get("api_key", "")),
                            str(aud_slot.get("max_output_tokens", 0)),
                            "fork-p1",
                            str(ttl_days),
                        ]
                    )
                    self.assertEqual(want_item["index"], idx)
                    self.assertEqual(want_item["audio_digest"], digest)
                    self.assertEqual(want_item["cache_key"], tr_key)

        for tc in self.vectors["request_fingerprint_cases"]:
            if tc["mode"] == "v2":
                self.assertEqual(request_fingerprint_v2(tc["idempotency_key"], tc["request"]), tc["expected"])

    def test_stdio_bridge_end_to_end(self) -> None:
        bridge_bin = os.environ.get("TIKU_BRIDGE_BIN", "").strip()
        if not bridge_bin:
            self.skipTest("未设置 TIKU_BRIDGE_BIN，跳过 stdio 端到端校验")

        proc = subprocess.Popen(
            [bridge_bin, "stdio", "--network-policy", "client_system"],
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            text=True,
            encoding="utf-8",
        )
        assert proc.stdin is not None and proc.stdout is not None

        def call(call_id: str, method: str, payload: dict | None = None) -> dict:
            env = {"api_version": "v1", "call_id": call_id, "method": method}
            if payload is not None:
                env["payload"] = payload
            proc.stdin.write(json.dumps(env, ensure_ascii=False) + "\n")
            proc.stdin.flush()
            line = proc.stdout.readline()
            self.assertTrue(line, "tiku-bridge 意外关闭输出流")
            return json.loads(line)

        try:
            meta = call("py-meta", "meta.info")
            self.assertTrue(meta["ok"])
            self.assertEqual(meta["data"]["api_version"], "v1")
            self.assertEqual(meta["data"]["abi_version"], 1)

            for i, tc in enumerate(self.vectors["cache_key_v2_cases"]):
                res = call(f"py-ck-{i}", "question.cache_keys", tc["input"])
                self.assertTrue(res["ok"], res)
                self.assertEqual(res["data"]["exact_cache_key"], tc["expected"]["exact_cache_key"])
                self.assertEqual(res["data"]["config_digest"], tc["expected"]["config_digest"])

            for i, tc in enumerate(self.vectors["answer_extract_cases"]):
                res = call(
                    f"py-ext-{i}",
                    "answer.extract",
                    {
                        "content": tc["content"],
                        "reasoning": tc["reasoning"],
                        "type": tc["type"],
                        "legacy": tc["legacy"],
                    },
                )
                self.assertTrue(res["ok"], res)
                self.assertEqual(res["data"]["answer"], tc["expected"])
        finally:
            proc.stdin.close()
            proc.stdout.close()
            proc.wait(timeout=5)
            self.assertEqual(proc.returncode, 0)

    def test_cabi_ctypes_end_to_end(self) -> None:
        lib_path = os.environ.get("TIKU_CABI_LIB", "").strip()
        if not lib_path:
            self.skipTest("未设置 TIKU_CABI_LIB，跳过 C-ABI ctypes 端到端校验")

        lib = ctypes.CDLL(lib_path)
        lib.tiku_abi_version.restype = ctypes.c_uint32
        lib.tiku_runtime_new.argtypes = [
            ctypes.c_char_p,
            ctypes.c_size_t,
            ctypes.POINTER(ctypes.c_void_p),
            ctypes.POINTER(ctypes.c_size_t),
        ]
        lib.tiku_runtime_new.restype = ctypes.c_uint64
        lib.tiku_runtime_free.argtypes = [ctypes.c_uint64]
        lib.tiku_invoke.argtypes = [
            ctypes.c_uint64,
            ctypes.c_char_p,
            ctypes.c_size_t,
            ctypes.POINTER(ctypes.c_void_p),
            ctypes.POINTER(ctypes.c_size_t),
        ]
        lib.tiku_invoke.restype = ctypes.c_int32
        lib.tiku_cancel.argtypes = [ctypes.c_uint64, ctypes.c_char_p, ctypes.c_size_t]
        lib.tiku_cancel.restype = ctypes.c_int32
        lib.tiku_bytes_free.argtypes = [ctypes.c_void_p]

        self.assertEqual(lib.tiku_abi_version(), 1)

        cfg = b'{"client":{"network_policy":"client_system"}}'
        err_ptr = ctypes.c_void_p()
        err_len = ctypes.c_size_t()
        handle = lib.tiku_runtime_new(cfg, len(cfg), ctypes.byref(err_ptr), ctypes.byref(err_len))
        self.assertNotEqual(handle, 0)
        try:
            # 无效句柄必须返回 -1 且不分配响应缓冲
            bad_ptr = ctypes.c_void_p()
            bad_len = ctypes.c_size_t()
            self.assertEqual(lib.tiku_invoke(999999, b"{}", 2, ctypes.byref(bad_ptr), ctypes.byref(bad_len)), -1)
            self.assertIsNone(bad_ptr.value)

            # 正常调用 question.cache_keys 与黄金向量逐字节一致
            tc = self.vectors["cache_key_v2_cases"][0]
            req = json.dumps({"api_version": "v1", "call_id": "ctypes-1", "method": "question.cache_keys", "payload": tc["input"]}).encode("utf-8")
            resp_ptr = ctypes.c_void_p()
            resp_len = ctypes.c_size_t()
            rc = lib.tiku_invoke(handle, req, len(req), ctypes.byref(resp_ptr), ctypes.byref(resp_len))
            self.assertEqual(rc, 0)
            self.assertIsNotNone(resp_ptr.value)
            raw = ctypes.string_at(resp_ptr.value, resp_len.value)
            lib.tiku_bytes_free(resp_ptr)

            parsed = json.loads(raw.decode("utf-8"))
            self.assertTrue(parsed["ok"], parsed)
            self.assertEqual(parsed["data"]["exact_cache_key"], tc["expected"]["exact_cache_key"])

            # 取消不存在的 call_id 返回 0
            self.assertEqual(lib.tiku_cancel(handle, b"missing-id", 10), 0)
        finally:
            lib.tiku_runtime_free(handle)


if __name__ == "__main__":
    unittest.main(verbosity=2)
