// Command snapshot 从 models.dev 生成内置的模型能力快照。
//
// 用法：
//
//	go run ./tools/snapshot                       # 从 models.dev 下载并生成快照
//	go run ./tools/snapshot -source catalog.json  # 使用本地文件生成
//
// 快照会写入 internal/catalog/data/snapshot.json.gz，随模块内置分发。
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/onprs/ByebyeOCS-Tiku/internal/catalog"
)

const sourceURL = catalog.SourceURL

func download(url string) ([]byte, error) {
	client := &http.Client{Timeout: 180 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载失败: HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}

func run(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("snapshot", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	source := fs.String("source", "", "本地 catalog.json 路径，留空则从 models.dev 下载")
	output := fs.String("output", "internal/catalog/data/snapshot.json.gz", "快照输出路径")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var raw []byte
	if *source != "" {
		data, err := os.ReadFile(*source)
		if err != nil {
			return fmt.Errorf("读取源文件失败: %w", err)
		}
		raw = data
	} else {
		fmt.Fprintln(stdout, "正在下载", sourceURL)
		data, err := download(sourceURL)
		if err != nil {
			return fmt.Errorf("下载失败: %w", err)
		}
		raw = data
	}

	snapshot, err := catalog.Build(raw, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("转换失败: %w", err)
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return fmt.Errorf("序列化失败: %w", err)
	}
	var compressed bytes.Buffer
	writer, err := gzip.NewWriterLevel(&compressed, gzip.BestCompression)
	if err != nil {
		return fmt.Errorf("压缩失败: %w", err)
	}
	if _, err = writer.Write(data); err != nil {
		return fmt.Errorf("压缩失败: %w", err)
	}
	if err = writer.Close(); err != nil {
		return fmt.Errorf("压缩失败: %w", err)
	}
	if dir := filepath.Dir(*output); dir != "" && dir != "." {
		if err = os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("创建输出目录失败: %w", err)
		}
	}
	if err = os.WriteFile(*output, compressed.Bytes(), 0644); err != nil {
		return fmt.Errorf("写入失败: %w", err)
	}
	fmt.Fprintf(stdout, "厂商 %d 个，条目 %d 条，未压缩 %.0f KB，压缩后 %.0f KB，写入 %s\n",
		len(snapshot.Vendors), len(snapshot.Models),
		float64(len(data))/1024, float64(compressed.Len())/1024, *output)
	return nil
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
