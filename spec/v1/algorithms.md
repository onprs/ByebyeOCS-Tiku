# ByebyeOCS-Tiku 语言无关契约与确定性算法规范（v1）

本规范定义跨语言（Go、Python、TypeScript/Node.js、Java/Kotlin、Swift、Dart/Flutter、Rust、C#、C/C++）接入 `ByebyeOCS-Tiku` 时必须一致的规范化规则、确定性哈希算法、答案提取规则、错误码与 JSON-Envelope 调度协议。

所有字符串长度均按 **UTF-8 字节长度** 计算；所有摘要均采用小写十六进制 **SHA-256**（64 字符）。

---

## 1. 通用编码原语

### 1.1 `HashString(input)`

- 计算 UTF-8 字符串 `input` 的 SHA-256，返回小写十六进制字符串。

### 1.2 `CanonicalHash(fields...)`

用于彻底消除不同编程语言 JSON 序列化在字段顺序、空格与 `omitempty` 上的差异。

对有序字符串列表 `fields[0..n-1]`，依次向同一个 SHA-256 哈希器写入：

```text
<utf8_byte_len(field)>:<field>\n
```

最终输出小写十六进制 SHA-256。

---

## 2. 题目与多媒体规范化

### 2.1 `CanonicalText(value)`

1. 使用正则 `<[^>]+>` 将全部 HTML 标签替换为空格 `" "`。
2. 执行标准 HTML 实体反转义（如 `&nbsp;` -> `\u00a0`、`&amp;` -> `&`、`&lt;` -> `<`）。
3. 将全部不间断空格 `\u00a0` 替换为普通 ASCII 空格 `" "`。
4. 使用正则 `\s+` 将连续空白折叠为单个 `" "`，并去除首尾空白。

### 2.2 `CanonicalOptions(value)`

1. 将 `\r\n` 与 `\r` 统一替换为 `\n`。
2. 按 `\n` 拆分为多行，对每一行去除首尾空白（保持行顺序不变）。
3. 以 `\n` 重新拼接并去除整体首尾空白。

### 2.3 媒体顺序摘要

- **`ImagesDigest(images)`**（图片列表按 1-based 顺序 `Index = 1..n`）：
  向 SHA-256 哈希器依次写入（空列表输出空输入的 SHA-256 `e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`）：
  ```text
  image:<index>:<byte_len(data)>:<raw_bytes>\x00
  ```
- **`AudiosDigest(audios)`**：
  - 无音频时返回空字符串 `""`。
  - 非空时依次写入：
    ```text
    audio:<index>:<byte_len(data)>:<raw_bytes>\x00
    ```
- **`AudioDigestList(audios)`**：
  按原顺序去重输出每段音频原始字节的小写 SHA-256 摘要。

---

## 3. 缓存键与幂等指纹（v2 默认语言无关规范）

### 3.1 `ScopeKeyHash(scope, scopeKey)`

- 若 `scope == "shared"`，固定返回 `"shared"`。
- 否则返回 `HashString(scopeKey)`。

### 3.2 基础题目缓存键 `BaseCacheKey`（`tiku-exact-cache-v1`）

输入字段列表（与 `v0.1.0` 完全兼容）：

```text
[
  "tiku-exact-cache-v1",
  offering_id,
  prompt_version,
  effective_normalization_version,   // 默认 "fork-n1/choice-text-v2"
  scope,
  scope_key_hash,
  question_type,
  CanonicalText(title),
  CanonicalOptions(options),
  ImagesDigest(images),
  // 仅当存在音频时追加第 11 项：
  "audios:" + AudiosDigest(audios)
]
```

对上述字段列表执行 `CanonicalHash`。

### 3.3 槽位配置摘要 `ConfigDigestV2`（`tiku-config-v2`）

按固定顺序 `["model", "caption", "audio"]` 编码 3 个槽位（仅当启用该回退槽位时为 `present`，否则为 `absent`）：

- 槽位缺失：追加单字段 `"<slot>:absent"`。
- 槽位存在：依次追加 9 个字段：
  ```text
  "<slot>:present", protocol, vendor, base_url, model, HashString(api_key),
  bool_str(vision), bool_str(audio), int_str(max_output_tokens)
  ```
  其中 `bool_str` 为 `"true"` / `"false"`，`int_str` 为十进制整数字符串。

在首部插入 `"tiku-config-v2"` 后执行 `CanonicalHash`。注意展示名称 `display_name` 不参与哈希，改名不会导致精确缓存失效。

### 3.4 精确缓存键 `ExactCacheKeyV2`（`tiku-exact-key-v2`）

```text
CanonicalHash(
  "tiku-exact-key-v2",
  base_cache_key,
  config_digest,
  int_str(effective_max_output_tokens),
  policy_ttl_field     // 未传 cache_policy 时为 "default"，传入时为 int_str(cache_policy.ttl_days)
)
```

### 3.5 音频逐字转写缓存键 `AudioTranscriptionKeyV2`（`tiku-audio-transcribe-v2`）

```text
CanonicalHash(
  "tiku-audio-transcribe-v2",
  scope,
  scope_key_hash,
  audio_digest,
  audio_slot.protocol,
  audio_slot.vendor,
  audio_slot.base_url,
  audio_slot.model,
  HashString(audio_slot.api_key),
  int_str(audio_slot.max_output_tokens),
  prompt_version,
  int_str(ttl_days)
)
```

### 3.6 幂等请求指纹 `RequestFingerprintV2`（`tiku-fingerprint-v2`）

依次编码：

```text
"tiku-fingerprint-v2",
idempotency_key, request_id, model_offering_id, mode, cache_scope, cache_scope_key,
question.title, question.options, question.type,
int_str(budget.max_output_tokens),
policy_flag ("present"|"absent"), policy_allow ("true"|"false"), policy_ttl (int_str),
"images:" + int_str(len(images)), images...,
"audios:" + int_str(len(audios)), audios...,
"image_inputs:" + int_str(len(image_inputs)), (kind, mime, path, data)...,
"audio_inputs:" + int_str(len(audio_inputs)), (kind, mime, path, data)...
```

执行 `CanonicalHash`。

---

## 4. 答案提取规则

1. 依次扫描 `content` 与 `reasoning`，按正则 `(?is)<answer>\s*(.*?)\s*</answer>` 提取首个非空标签正文；若存在标签但全为空，返回 `""`；若无标签，返回 `TrimSpace(content)`。
2. **`ExtractSubmissionAnswer`（默认 `choice-text-v2`）**：
   - `single`：保留完整正文；仅当正文为单个小写字母 `[a-z]` 时转为大写。
   - `judgement`：保留完整正文（如 `对`/`错`/`true`/`false`）。
   - `multiple`：若存在标签且提取到英文字母序列，转大写并以 `#` 连接（如 `A#C`）；否则保留正文。
   - `completion` / `shortanswer`：保留完整正文。

---

## 5. JSON-Envelope 统一调度协议

所有跨语言通道（C-ABI、Mobile Facade、Sidecar `/v1/rpc`、stdio NDJSON、WASM）遵循同一信封格式：

- 请求：`api_version`（默认 `"v1"`）、`call_id`（用于并发关联与实时取消）、`method`、`timeout_ms`、`payload`。
- 响应：`api_version`、`call_id`、`ok`、`data`（`ok=true`）、`error`（`ok=false`，含 `code`/`message`/`http_status`/`retryable`/`details`）、`meta.latency_ms`。
- 取消：支持带外调用 `tiku_cancel(handle, call_id)` / `Runtime.Cancel(callID)` / `POST /v1/calls/{call_id}/cancel` 或在复用流中发送 `method: "bridge.cancel"`。

### 方法清单

| 分类 | 方法名 | 说明 |
| :--- | :--- | :--- |
| 元信息与控制 | `meta.info` / `bridge.cancel` | 查询运行时版本与限制 / 取消在途调用 |
| L1 无状态计算 | `question.prepare` / `question.cache_keys` / `answer.extract` | 规范化、媒体校验、确定性缓存键与答案提取 |
| L1 无状态执行 | `solver.solve` | 单次无状态多模态作答（支持内联槽位与预计算音频转写） |
| L1 上游探测 | `upstream.check_reachability` / `upstream.discover_models` / `upstream.test_endpoint` | 0-token 连通测试、上游目录发现与端点功能测试 |
| 内置目录 | `catalog.info` / `catalog.lookup` / `catalog.vendors` / `catalog.vendor_models` / `catalog.enrich` | 查询内置 `models.dev` 精简模型能力快照 |
| L2 有状态（可选） | `engine.answer` / `engine.request_status` / `engine.invalidate_cache` / `engine.replace_registry` / `engine.list_models` / `engine.set_model_disabled` / `engine.test_model` | 启用 `enable_engine: true` 时开放的幂等、精确缓存与注册表管理 |
