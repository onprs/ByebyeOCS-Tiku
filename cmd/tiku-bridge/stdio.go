package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/onprs/ByebyeOCS-Tiku/bridge"
	"github.com/onprs/ByebyeOCS-Tiku/contract"
)

type stdioOptions struct {
	MaxLineBytes   int64
	MaxConcurrency int
	MaxQueueSize   int
}

// serveStdio 以 NDJSON（每行一条 JSON-Envelope）并发处理 stdin 请求并串行安全写出 stdout。
// 读取循环永不阻塞在业务并发槽位上：普通请求入有界工作队列（队列满立即返回可重试背压错误），
// bridge.cancel 始终即时内联执行，确保在并发打满时仍可立刻取消在途请求。
func serveStdio(ctx context.Context, disp *bridge.Dispatcher, stdin io.Reader, stdout io.Writer, opts stdioOptions) error {
	maxLine := opts.MaxLineBytes
	if maxLine <= 0 {
		maxLine = defaultMaxBodyBytes
	}
	maxConc := opts.MaxConcurrency
	if maxConc <= 0 {
		maxConc = 8
	}
	maxQueue := opts.MaxQueueSize
	if maxQueue <= 0 {
		maxQueue = max(maxConc*4, 64)
	}

	reader := bufio.NewReaderSize(stdin, 256<<10)
	jobs := make(chan []byte, maxQueue)
	var (
		writeMu sync.Mutex
		wg      sync.WaitGroup
	)

	writeLine := func(data []byte) {
		writeMu.Lock()
		_, _ = stdout.Write(data)
		_, _ = stdout.Write([]byte{'\n'})
		writeMu.Unlock()
	}

	for i := 0; i < maxConc; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for payload := range jobs {
				resp := disp.Invoke(ctx, payload)
				writeLine(resp)
			}
		}()
	}

	var readErr error
	for {
		line, tooLong, err := readLineBounded(reader, maxLine)
		if tooLong {
			resp, _ := json.Marshal(contract.EnvelopeResponse{
				APIVersion: contract.APIVersion,
				OK:         false,
				Error:      contract.NewError(contract.CodeMediaLimitExceeded, "单行请求超过最大字节上限", http.StatusRequestEntityTooLarge, false),
			})
			writeLine(resp)
		} else if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			var peek struct {
				CallID string `json:"call_id"`
				Method string `json:"method"`
			}
			_ = json.Unmarshal(trimmed, &peek)
			if strings.TrimSpace(peek.Method) == "bridge.cancel" {
				// 取消命令即时执行，永不受并发工作队列阻塞。
				resp := disp.Invoke(ctx, trimmed)
				writeLine(resp)
			} else {
				reqCopy := append([]byte(nil), trimmed...)
				select {
				case jobs <- reqCopy:
				default:
					resp, _ := json.Marshal(contract.EnvelopeResponse{
						APIVersion: contract.APIVersion,
						CallID:     strings.TrimSpace(peek.CallID),
						OK:         false,
						Error:      contract.NewError(contract.CodeUpstreamRateLimited, "stdio 并发队列已满，请稍后重试", http.StatusTooManyRequests, true),
					})
					writeLine(resp)
				}
			}
		}

		if err == io.EOF {
			break
		}
		if err != nil {
			readErr = err
			break
		}
	}

	close(jobs)
	wg.Wait()
	return readErr
}

func readLineBounded(r *bufio.Reader, maxBytes int64) ([]byte, bool, error) {
	var buf []byte
	tooLong := false
	for {
		frag, err := r.ReadSlice('\n')
		if !tooLong {
			if int64(len(buf)+len(frag)) > maxBytes {
				tooLong = true
				buf = nil
			} else {
				buf = append(buf, frag...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return buf, tooLong, err
	}
}
