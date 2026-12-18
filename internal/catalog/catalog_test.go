package catalog

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"testing"
)

func testCatalog(t *testing.T) *Catalog {
	t.Helper()
	snapshot := Snapshot{
		Generated: "2026-01-01T00:00:00Z",
		Vendors: map[string]string{
			"openai": "OpenAI", "anthropic": "Anthropic", "relay": "中转",
		},
		Models: map[string]SnapshotEntry{
			"openai/gpt-4o":                        {Name: "GPT-4o", Vision: true, ToolCall: true, Context: 128000},
			"openai/gpt-4o-mini":                   {Name: "GPT-4o mini", Vision: true},
			"relay/gpt-4o":                         {Name: "GPT-4o", Vision: true, ToolCall: true},
			"anthropic/claude-3-5-sonnet":          {Name: "Claude 3.5 Sonnet", Vision: true, Canonical: "anthropic/claude-3-5-sonnet-20241022"},
			"anthropic/claude-3-5-sonnet-20241022": {Name: "Claude 3.5 Sonnet", Vision: true, ToolCall: true},
			"anthropic/claude-3-5-haiku":           {Name: "Claude 3.5 Haiku", ToolCall: true},
			"anthropic/claude-3-7-sonnet-20250219": {Name: "Claude 3.7 Sonnet", Vision: true, Spec: true},
			"relay/deepseek-chat":                  {Name: "DeepSeek Chat", ToolCall: true},
		},
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err = writer.Write(data); err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	c, err := Load(compressed.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLookup(t *testing.T) {
	c := testCatalog(t)
	cases := []struct {
		name    string
		vendor  string
		model   string
		found   bool
		method  string
		entryID string
		vision  bool
	}{
		{"厂商内精确", "openai", "gpt-4o", true, "vendor", "openai/gpt-4o", true},
		{"厂商内未命中不跨厂商", "openai", "deepseek-chat", false, "", "", false},
		{"全局精确优先权威厂商", "", "gpt-4o", true, "exact", "openai/gpt-4o", true},
		{"全局精确单个候选", "", "deepseek-chat", true, "exact", "relay/deepseek-chat", false},
		{"大小写不敏感", "", "GPT-4O", true, "exact", "openai/gpt-4o", true},
		{"带前缀完整标识", "", "relay/deepseek-chat", true, "exact", "relay/deepseek-chat", false},
		{"规范标识重定向", "anthropic", "claude-3-5-sonnet", true, "canonical", "anthropic/claude-3-5-sonnet-20241022", true},
		{"日期后缀归一化", "anthropic", "claude-3-5-haiku-20241022", true, "normalized", "anthropic/claude-3-5-haiku", false},
		{"未匹配", "openai", "no-such-model", false, "", "", false},
		{"模型为空", "openai", "", false, "", "", false},
		{"厂商为空且无同名条目", "", "no-such-model", false, "", "", false},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			match := c.Lookup(item.vendor, item.model)
			if match.Found != item.found {
				t.Fatalf("Found = %v，期望 %v（命中 %s）", match.Found, item.found, match.Entry.ID)
			}
			if !item.found {
				return
			}
			if match.Method != item.method {
				t.Errorf("Method = %q，期望 %q", match.Method, item.method)
			}
			if match.Entry.ID != item.entryID {
				t.Errorf("Entry.ID = %q，期望 %q", match.Entry.ID, item.entryID)
			}
			if match.Entry.Vision != item.vision {
				t.Errorf("Vision = %v，期望 %v", match.Entry.Vision, item.vision)
			}
		})
	}
}

func TestVendorModels(t *testing.T) {
	c := testCatalog(t)
	models := c.VendorModels("openai")
	if len(models) != 2 {
		t.Fatalf("openai 模型数 = %d，期望 2", len(models))
	}
	if models[0].Name != "GPT-4o" || models[1].Name != "GPT-4o mini" {
		t.Errorf("排序结果 = %q, %q", models[0].Name, models[1].Name)
	}
	// 厂商无关层的历史条目不应出现在候选列表中，但仍可用于能力查询。
	for _, entry := range c.VendorModels("anthropic") {
		if entry.Spec {
			t.Errorf("候选列表包含规范条目 %s", entry.ID)
		}
	}
	if len(c.VendorModels("anthropic")) != 3 {
		t.Errorf("anthropic 候选数 = %d，期望 3", len(c.VendorModels("anthropic")))
	}
	if match := c.Lookup("anthropic", "claude-3-7-sonnet"); !match.Found || !match.Entry.Spec {
		t.Errorf("规范条目应可用于能力查询: %+v", match)
	}
	if name := c.VendorName("openai"); name != "OpenAI" {
		t.Errorf("VendorName = %q", name)
	}
	if name := c.VendorName("unknown"); name != "unknown" {
		t.Errorf("未知厂商应回落为标识本身，实际 %q", name)
	}
	if generated := c.Generated(); generated != "2026-01-01T00:00:00Z" {
		t.Errorf("Generated = %q", generated)
	}
	if vendors := c.Vendors(); len(vendors) != 3 {
		t.Errorf("厂商数 = %d，期望 3", len(vendors))
	}
}

// TestBuiltinSnapshot 校验内置快照可加载且能识别常见模型，数据变化时只做宽松断言。
func TestBuiltinSnapshot(t *testing.T) {
	c, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	if c.Generated() == "" {
		t.Error("内置快照缺少生成时间")
	}
	vision, tool := 0, 0
	for vendor, models := range map[string][]string{
		"openai":    {"gpt-4o"},
		"anthropic": {"claude-sonnet-4-5"},
		"google":    {"gemini-2.5-flash"},
	} {
		for _, model := range models {
			match := c.Lookup(vendor, model)
			if !match.Found {
				t.Errorf("内置快照未命中 %s/%s", vendor, model)
				continue
			}
			if match.Entry.Vision {
				vision++
			}
			if match.Entry.ToolCall {
				tool++
			}
		}
	}
	if vision == 0 || tool == 0 {
		t.Errorf("内置快照能力字段异常：vision=%d tool=%d", vision, tool)
	}
}

const buildSource = `{
  "providers": {
    "openai": {"name": "OpenAI", "models": {
      "gpt-4o": {"name": "GPT-4o", "tool_call": true, "reasoning": true, "modalities": {"input": ["text", "image"]}, "limit": {"context": 128000}},
      "gpt-4.1": {"name": "GPT-4.1", "tool_call": true, "modalities": {"input": ["text"]}}
    }},
    "relay": {"name": "中转", "models": {
      "gpt-4o": {"name": "GPT-4o 转发", "modalities": {"input": ["text", "image"]}, "canonical_model_id": "openai/gpt-4o"}
    }}
  },
  "models": {
    "openai/gpt-4o": {"name": "GPT-4o", "tool_call": true, "reasoning": true, "modalities": {"input": ["text", "image"]}, "limit": {"context": 128000}},
    "tencent/hy3": {"name": "混元 3", "modalities": {"input": ["text"]}}
  }
}`

func TestBuild(t *testing.T) {
	snapshot, err := Build([]byte(buildSource), "2026-01-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Generated != "2026-01-01T00:00:00Z" {
		t.Errorf("Generated = %q", snapshot.Generated)
	}
	entry, ok := snapshot.Models["openai/gpt-4o"]
	if !ok {
		t.Fatal("缺少 openai/gpt-4o")
	}
	if !entry.Vision || !entry.ToolCall || !entry.Reasoning || entry.Context != 128000 {
		t.Errorf("openai/gpt-4o 能力异常: %+v", entry)
	}
	if relay := snapshot.Models["relay/gpt-4o"]; relay.Canonical != "openai/gpt-4o" {
		t.Errorf("relay/gpt-4o 规范标识 = %q", relay.Canonical)
	}
	spec, ok := snapshot.Models["tencent/hy3"]
	if !ok {
		t.Error("规范条目 tencent/hy3 未合并")
	}
	if !spec.Spec {
		t.Error("规范条目应带 Spec 标记")
	}
	if provider := snapshot.Models["openai/gpt-4o"]; provider.Spec {
		t.Error("厂商条目不应带 Spec 标记")
	}
	if snapshot.Vendors["tencent"] != "tencent" {
		t.Errorf("规范条目厂商未登记: %q", snapshot.Vendors["tencent"])
	}
	if plain := snapshot.Models["openai/gpt-4.1"]; plain.Vision {
		t.Error("纯文本模型被判定为视觉模型")
	}
	if _, err = Build([]byte(`{}`), ""); err == nil {
		t.Error("空数据应返回错误")
	}
	if _, err = Build([]byte(`{`), ""); err == nil {
		t.Error("非法数据应返回错误")
	}
}
