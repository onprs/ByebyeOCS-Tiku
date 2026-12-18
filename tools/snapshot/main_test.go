package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onprs/ByebyeOCS-Tiku/internal/catalog"
)

func TestRunOfflineSnapshotBuild(t *testing.T) {
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "catalog.json")
	outputPath := filepath.Join(dir, "nested", "snapshot.json.gz")
	sample := `{
		"providers": {
			"openai": {
				"name": "OpenAI",
				"models": {
					"gpt-4o": {
						"name": "GPT-4o",
						"tool_call": true,
						"reasoning": false,
						"modalities": {"input": ["text", "image", "audio"]},
						"limit": {"context": 128000}
					}
				}
			}
		}
	}`
	if err := os.WriteFile(sourcePath, []byte(sample), 0600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run([]string{"-source", sourcePath, "-output", outputPath}, &out); err != nil {
		t.Fatalf("离线生成快照失败: %v", err)
	}
	if !strings.Contains(out.String(), "厂商 1 个") || !strings.Contains(out.String(), "条目 1 条") {
		t.Fatalf("输出统计异常: %s", out.String())
	}

	compressed, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("读取输出快照失败: %v", err)
	}
	loaded, err := catalog.Load(compressed)
	if err != nil {
		t.Fatalf("加载生成快照失败: %v", err)
	}
	match := loaded.Lookup("openai", "gpt-4o")
	if !match.Found || !match.Entry.Vision || !match.Entry.Audio || !match.Entry.ToolCall || match.Entry.Context != 128000 {
		t.Fatalf("生成快照内容不符: %+v", match)
	}
}

func TestRunRejectsInvalidSource(t *testing.T) {
	dir := t.TempDir()
	badSource := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badSource, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run([]string{"-source", badSource, "-output", filepath.Join(dir, "out.json.gz")}, &out); err == nil {
		t.Fatal("空模型库源应返回错误")
	}
}
