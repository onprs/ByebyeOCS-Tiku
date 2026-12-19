package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/onprs/ByebyeOCS-Tiku/bridge"
	"github.com/onprs/ByebyeOCS-Tiku/contract"
	"github.com/onprs/ByebyeOCS-Tiku/tikutest"
)

func samplePNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{G: 200, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestHTTPBridgeRESTMultipartAuthAndRPC(t *testing.T) {
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		return tikutest.ChatReply{
			Content:          "<answer>WHO</answer>",
			PromptTokens:     30,
			CompletionTokens: 10,
			TotalTokens:      40,
		}
	})

	disp, err := bridge.New(contract.RuntimeConfig{
		Client: contract.ClientConfig{
			NetworkPolicy: contract.NetworkPolicyServerLocalTest,
			AllowLoopback: true,
			CAFile:        upstream.CAFile,
			TimeoutMS:     10000,
		},
		EnableEngine:   true,
		DefaultModelID: "m1",
		Models: []contract.ModelSpec{{
			ID: "m1", DisplayName: "视觉模型", Protocol: contract.ProtocolOpenAIChat,
			BaseURL: upstream.BaseURL, APIKey: "k1", Model: "gpt-4o", Vision: true, MaxOutputTokens: 1024,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer disp.Close()

	srv := httptest.NewServer(newHTTPHandler(disp, httpHandlerOptions{BearerToken: "bridge-secret"}))
	defer srv.Close()

	// 1. /healthz 无需鉴权
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz 异常: resp=%v err=%v", resp, err)
	}
	resp.Body.Close()

	// 2. 缺令牌应返回 401 且错误码为独立 unauthorized（不与上游 model_auth_failed 混淆）
	resp, err = http.Get(srv.URL + "/v1/meta")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("无鉴权调用 /v1/meta 应返回 401，得到 %v %v", resp, err)
	}
	unauthBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(unauthBody), `"code":"unauthorized"`) {
		t.Fatalf("401 响应错误码应为 unauthorized，得到 %s", unauthBody)
	}

	// 3. 带令牌通过 multipart/form-data 调用 /v1/solve（带二进制图片上传）
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	payloadJSON, _ := json.Marshal(map[string]any{
		"question": map[string]any{"title": "看图答题", "options": "A. WHO", "type": "single"},
		"target": map[string]any{
			"id": "m1", "protocol": "openai-chat", "base_url": upstream.BaseURL,
			"api_key": "k1", "model": "gpt-4o", "vision": true,
		},
	})
	_ = mw.WriteField("payload", string(payloadJSON))
	fw, err := mw.CreateFormFile("images", "q.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(samplePNGBytes(t))
	_ = mw.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/solve", &body)
	req.Header.Set("Authorization", "Bearer bridge-secret")
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"answer":"WHO"`) {
		t.Fatalf("multipart /v1/solve 失败: status=%d body=%s", resp.StatusCode, raw)
	}

	// 4. 带令牌通过 /v1/engine/answer + Idempotency-Key
	engReqBody := `{"request_id":"req-http-001","model_offering_id":"m1","mode":"cache_first","cache_scope":"user","cache_scope_key":"http-user-0001","question":{"title":"缩写？","options":"A. WHO","type":"single"}}`
	engReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/engine/answer", strings.NewReader(engReqBody))
	engReq.Header.Set("Authorization", "Bearer bridge-secret")
	engReq.Header.Set("Idempotency-Key", "idem-http-001")
	engResp, err := http.DefaultClient.Do(engReq)
	if err != nil {
		t.Fatal(err)
	}
	defer engResp.Body.Close()
	engRaw, _ := io.ReadAll(engResp.Body)
	if engResp.StatusCode != http.StatusOK || !strings.Contains(string(engRaw), `"answer":"WHO"`) {
		t.Fatalf("/v1/engine/answer 失败: status=%d body=%s", engResp.StatusCode, engRaw)
	}
}

func TestStdioConcurrentMultiplexAndCancel(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		close(started)
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
		return tikutest.ChatReply{Content: "<answer>A</answer>", PromptTokens: 10, CompletionTokens: 2, TotalTokens: 12}
	})
	defer close(release)

	disp, err := bridge.New(contract.RuntimeConfig{
		Client: contract.ClientConfig{
			NetworkPolicy: contract.NetworkPolicyServerLocalTest,
			AllowLoopback: true,
			CAFile:        upstream.CAFile,
			TimeoutMS:     10000,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer disp.Close()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	done := make(chan error, 1)
	go func() {
		done <- serveStdio(context.Background(), disp, inR, outW, stdioOptions{MaxConcurrency: 4})
		_ = outW.Close()
	}()

	slowReq, _ := json.Marshal(map[string]any{
		"call_id": "stdio-slow-1",
		"method":  "solver.solve",
		"payload": map[string]any{
			"question": map[string]any{"title": "等待取消的题目", "type": "single"},
			"target": map[string]any{
				"protocol": "openai-chat", "base_url": upstream.BaseURL, "api_key": "k", "model": "gpt-4o",
			},
		},
	})
	_, _ = inW.Write(append(slowReq, '\n'))
	<-started

	// 发送 bridge.cancel 取消正在运行的 stdio-slow-1
	_, _ = inW.Write([]byte(`{"call_id":"stdio-cancel-1","method":"bridge.cancel","payload":{"call_id":"stdio-slow-1"}}` + "\n"))
	_ = inW.Close()

	scanner := bufio.NewScanner(outR)
	results := make(map[string]contract.EnvelopeResponse)
	for scanner.Scan() {
		var env contract.EnvelopeResponse
		if err := json.Unmarshal(scanner.Bytes(), &env); err != nil {
			t.Fatalf("stdio 输出非法 JSON: %s err=%v", scanner.Text(), err)
		}
		results[env.CallID] = env
	}
	if err := <-done; err != nil {
		t.Fatalf("serveStdio 返回错误: %v", err)
	}
	if !results["stdio-cancel-1"].OK {
		t.Fatalf("bridge.cancel 应成功: %+v", results["stdio-cancel-1"])
	}
	slowRes := results["stdio-slow-1"]
	if slowRes.OK || slowRes.Error == nil || slowRes.Error.Code != contract.CodeRequestCancelled {
		t.Fatalf("被取消请求应返回 request_cancelled，实际: %+v", slowRes)
	}
}

func TestHTTPBridgeUnixSocketAndNonLoopbackAuthGuard(t *testing.T) {
	// 非回环 TCP 无鉴权必须被拒绝
	var out, errBuf bytes.Buffer
	err := runServe([]string{"--listen", "0.0.0.0:18093"}, &out, &errBuf)
	if err == nil || !strings.Contains(err.Error(), "--token-env") {
		t.Fatalf("非回环 TCP 无鉴权监听应被拒绝，实际: %v", err)
	}
	// CLI 必须拒绝 custom_transport
	if err := runServe([]string{"--network-policy", "custom_transport"}, &out, &errBuf); err == nil {
		t.Fatal("serve 应拒绝 --network-policy custom_transport")
	}
	if err := runStdioCmd([]string{"--network-policy", "custom_transport"}, strings.NewReader(""), &out, &errBuf); err == nil {
		t.Fatal("stdio 应拒绝 --network-policy custom_transport")
	}

	if runtime.GOOS == "windows" {
		return
	}
	disp, err := bridge.New(contract.RuntimeConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer disp.Close()

	sockPath := filepath.Join(t.TempDir(), "tiku.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: newHTTPHandler(disp, httpHandlerOptions{})}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
			},
		},
	}
	resp, err := client.Get("http://unix/v1/meta")
	if err != nil {
		t.Fatalf("通过 Unix Socket 访问 /v1/meta 失败: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"api_version":"v1"`) {
		t.Fatalf("Unix Socket 响应异常: status=%d body=%s", resp.StatusCode, body)
	}
}

func TestStdioCancelNeverStarvesWhenConcurrencyFull(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		select {
		case <-started:
		default:
			close(started)
		}
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
		return tikutest.ChatReply{Content: "<answer>A</answer>", PromptTokens: 10, CompletionTokens: 2, TotalTokens: 12}
	})
	defer close(release)

	disp, err := bridge.New(contract.RuntimeConfig{
		Client: contract.ClientConfig{
			NetworkPolicy: contract.NetworkPolicyServerLocalTest,
			AllowLoopback: true,
			CAFile:        upstream.CAFile,
			TimeoutMS:     10000,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer disp.Close()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		// 并发上限为 1：发送 1 条慢请求 + 1 条排队请求后，紧随其后的 bridge.cancel 必须立刻生效而非饥饿。
		done <- serveStdio(context.Background(), disp, inR, outW, stdioOptions{MaxConcurrency: 1, MaxQueueSize: 4})
		_ = outW.Close()
	}()

	slowReq, _ := json.Marshal(map[string]any{
		"call_id": "full-slow-1",
		"method":  "solver.solve",
		"payload": map[string]any{
			"question": map[string]any{"title": "占满单并发的请求", "type": "single"},
			"target": map[string]any{
				"protocol": "openai-chat", "base_url": upstream.BaseURL, "api_key": "k", "model": "gpt-4o",
			},
		},
	})
	_, _ = inW.Write(append(slowReq, '\n'))
	<-started

	// 第二条普通请求入队，第三条 bridge.cancel 必须立刻读取执行取消 full-slow-1。
	_, _ = inW.Write([]byte(`{"call_id":"queued-meta-2","method":"meta.info"}` + "\n"))
	_, _ = inW.Write([]byte(`{"call_id":"cancel-full-1","method":"bridge.cancel","payload":{"call_id":"full-slow-1"}}` + "\n"))
	_ = inW.Close()

	scanner := bufio.NewScanner(outR)
	results := make(map[string]contract.EnvelopeResponse)
	for scanner.Scan() {
		var env contract.EnvelopeResponse
		if err := json.Unmarshal(scanner.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		results[env.CallID] = env
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !results["cancel-full-1"].OK {
		t.Fatalf("并发满载时 bridge.cancel 应成功: %+v", results["cancel-full-1"])
	}
	if results["full-slow-1"].OK || results["full-slow-1"].Error == nil || results["full-slow-1"].Error.Code != contract.CodeRequestCancelled {
		t.Fatalf("full-slow-1 应被即时取消: %+v", results["full-slow-1"])
	}
	if !results["queued-meta-2"].OK {
		t.Fatalf("排队请求在取消释放槽位后应顺利完成: %+v", results["queued-meta-2"])
	}
}

func TestVersionConfigFileAndMaxBodyLimit(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := run([]string{"version"}, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "tiku-bridge") || !strings.Contains(stdout.String(), "api=v1") {
		t.Fatalf("version 输出异常: %q", stdout.String())
	}

	// 验证配置文件加载，并在 serve 模式强制锁死 allow_local_file_media=false
	cfgPath := filepath.Join(t.TempDir(), "bridge.json")
	if err := os.WriteFile(cfgPath, []byte(`{"client":{"network_policy":"client_system","allow_local_file_media":true},"enable_engine":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadRuntimeConfigFile(cfgPath)
	if err != nil || !cfg.EnableEngine || cfg.Client.NetworkPolicy != contract.NetworkPolicyClientSystem || !cfg.Client.AllowLocalFileMedia {
		t.Fatalf("配置文件加载异常: cfg=%+v err=%v", cfg, err)
	}

	// 验证超过 MaxBodyBytes 返回 413 与 media_limit_exceeded
	disp, err := bridge.New(contract.RuntimeConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer disp.Close()
	srv := httptest.NewServer(newHTTPHandler(disp, httpHandlerOptions{MaxBodyBytes: 64}))
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/v1/rpc", "application/json", strings.NewReader(strings.Repeat("x", 200)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(string(raw), `"code":"media_limit_exceeded"`) {
		t.Fatalf("超长请求体应返回 413 media_limit_exceeded，得到 status=%d body=%s", resp.StatusCode, raw)
	}
}
