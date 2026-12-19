package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/onprs/ByebyeOCS-Tiku/tikutest"
)

func TestCABISharedLibraryEndToEnd(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("C 共享库端到端编译验证仅在具备 gcc/clang 的 Unix 宿主执行")
	}
	cc, err := exec.LookPath("gcc")
	if err != nil {
		cc, err = exec.LookPath("clang")
		if err != nil {
			t.Skip("未检测到 gcc/clang，跳过 C-ABI 端到端测试")
		}
	}

	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		return tikutest.ChatReply{
			Content:          "<answer>WHO</answer>",
			PromptTokens:     25,
			CompletionTokens: 5,
			TotalTokens:      30,
		}
	})

	tmpDir := t.TempDir()
	libExt := ".so"
	if runtime.GOOS == "darwin" {
		libExt = ".dylib"
	}
	libPath := filepath.Join(tmpDir, "libtiku"+libExt)
	buildCmd := exec.Command("go", "build", "-buildmode=c-shared", "-o", libPath, ".")
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=1")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("编译 C-ABI 共享库失败: %v\n%s", err, out)
	}

	cSource := `#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "tiku.h"

int main(int argc, char** argv) {
    if (argc < 3) return 2;
    if (tiku_abi_version() != 1) return 3;

    char cfg[1024];
    snprintf(cfg, sizeof(cfg), "{\"client\":{\"network_policy\":\"server_local_test\",\"allow_loopback\":true,\"ca_file\":\"%s\"}}", argv[2]);
    char* err = NULL;
    size_t err_len = 0;
    uint64_t h = tiku_runtime_new(cfg, strlen(cfg), &err, &err_len);
    if (h == 0) {
        fprintf(stderr, "runtime_new failed: %s\n", err ? err : "unknown");
        tiku_bytes_free(err);
        return 4;
    }

    const char* meta_req = "{\"api_version\":\"v1\",\"call_id\":\"c-meta\",\"method\":\"meta.info\"}";
    char* resp = NULL;
    size_t resp_len = 0;

    /* 校验无效句柄返回 TIKU_ERR_INVALID_HANDLE 且不分配 resp（防调用方泄漏） */
    if (tiku_invoke(999999, meta_req, strlen(meta_req), &resp, &resp_len) != TIKU_ERR_INVALID_HANDLE || resp != NULL || resp_len != 0) {
        tiku_runtime_free(h);
        return 10;
    }
    /* 校验超限 size_t（超过 64 MiB）返回 TIKU_ERR_INVALID_ARGS 且不触发 CGO panic */
    if (tiku_invoke(h, meta_req, (size_t)TIKU_MAX_INPUT_BYTES + 1u, &resp, &resp_len) != TIKU_ERR_INVALID_ARGS || resp != NULL) {
        tiku_runtime_free(h);
        return 11;
    }

    if (tiku_invoke(h, meta_req, strlen(meta_req), &resp, &resp_len) != TIKU_OK) return 5;
    if (!resp || strstr(resp, "\"ok\":true") == NULL) {
        fprintf(stderr, "meta failed: %s\n", resp ? resp : "null");
        tiku_bytes_free(resp);
        tiku_runtime_free(h);
        return 6;
    }
    tiku_bytes_free(resp);

    char solve_req[2048];
    snprintf(solve_req, sizeof(solve_req),
        "{\"api_version\":\"v1\",\"call_id\":\"c-solve\",\"method\":\"solver.solve\",\"payload\":{"
        "\"question\":{\"title\":\"WHO?\",\"options\":\"A. WHO\\nB. WTO\",\"type\":\"single\"},"
        "\"target\":{\"id\":\"m1\",\"protocol\":\"openai-chat\",\"base_url\":\"%s\",\"api_key\":\"k\",\"model\":\"gpt-4o\"}}}",
        argv[1]);
    resp = NULL;
    resp_len = 0;
    if (tiku_invoke(h, solve_req, strlen(solve_req), &resp, &resp_len) != TIKU_OK) return 7;
    if (!resp || strstr(resp, "\"answer\":\"WHO\"") == NULL || strstr(resp, "\"model_id\":\"m1\"") == NULL) {
        fprintf(stderr, "solve unexpected: %s\n", resp ? resp : "null");
        tiku_bytes_free(resp);
        tiku_runtime_free(h);
        return 8;
    }
    printf("%s\n", resp);
    tiku_bytes_free(resp);
    tiku_runtime_free(h);
    return 0;
}
`
	cFile := filepath.Join(tmpDir, "harness.c")
	if err := os.WriteFile(cFile, []byte(cSource), 0600); err != nil {
		t.Fatal(err)
	}
	harnessBin := filepath.Join(tmpDir, "harness")
	ccCmd := exec.Command(cc, cFile, "-Iinclude", "-L"+tmpDir, "-ltiku", "-Wl,-rpath,"+tmpDir, "-o", harnessBin)
	if out, err := ccCmd.CombinedOutput(); err != nil {
		t.Fatalf("编译 C 测试程序失败: %v\n%s", err, out)
	}
	runCmd := exec.Command(harnessBin, upstream.BaseURL, upstream.CAFile)
	out, err := runCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("运行 C 测试程序失败: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), `"answer":"WHO"`) {
		t.Fatalf("C-ABI 返回内容异常: %s", out)
	}
}

func TestCABICooperativeCancelFromPthread(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("pthread C 取消测试仅在 Unix 宿主执行")
	}
	cc, err := exec.LookPath("gcc")
	if err != nil {
		cc, err = exec.LookPath("clang")
		if err != nil {
			t.Skip("未检测到 gcc/clang，跳过 C-ABI 取消测试")
		}
	}

	release := make(chan struct{})
	defer close(release)
	upstream := tikutest.NewFakeUpstream(t, func(req tikutest.ChatRequest) tikutest.ChatReply {
		<-release
		return tikutest.ChatReply{Content: "<answer>A</answer>", PromptTokens: 10, CompletionTokens: 2, TotalTokens: 12}
	})

	tmpDir := t.TempDir()
	libExt := ".so"
	if runtime.GOOS == "darwin" {
		libExt = ".dylib"
	}
	libPath := filepath.Join(tmpDir, "libtiku"+libExt)
	buildCmd := exec.Command("go", "build", "-buildmode=c-shared", "-o", libPath, ".")
	buildCmd.Env = append(os.Environ(), "CGO_ENABLED=1")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("编译共享库失败: %v\n%s", err, out)
	}

	cSource := `#include <pthread.h>
#include <stdio.h>
#include <string.h>
#include <unistd.h>
#include "tiku.h"

struct cancel_args {
    uint64_t handle;
    const char* call_id;
};

static void* canceller(void* arg) {
    struct cancel_args* a = (struct cancel_args*)arg;
    for (int i = 0; i < 100; i++) {
        if (tiku_cancel(a->handle, a->call_id, strlen(a->call_id)) == 1) {
            return NULL;
        }
        usleep(10000);
    }
    return NULL;
}

int main(int argc, char** argv) {
    if (argc < 3) return 2;
    char cfg[1024];
    snprintf(cfg, sizeof(cfg), "{\"client\":{\"network_policy\":\"server_local_test\",\"allow_loopback\":true,\"ca_file\":\"%s\"}}", argv[2]);
    char* err = NULL;
    size_t err_len = 0;
    uint64_t h = tiku_runtime_new(cfg, strlen(cfg), &err, &err_len);
    if (h == 0) {
        tiku_bytes_free(err);
        return 3;
    }

    struct cancel_args args = { h, "pthread-cancel-1" };
    pthread_t th;
    pthread_create(&th, NULL, canceller, &args);

    char req[2048];
    snprintf(req, sizeof(req),
        "{\"api_version\":\"v1\",\"call_id\":\"pthread-cancel-1\",\"method\":\"solver.solve\",\"payload\":{"
        "\"question\":{\"title\":\"慢请求\",\"type\":\"single\"},"
        "\"target\":{\"protocol\":\"openai-chat\",\"base_url\":\"%s\",\"api_key\":\"k\",\"model\":\"gpt-4o\"}}}",
        argv[1]);
    char* resp = NULL;
    size_t resp_len = 0;
    int32_t rc = tiku_invoke(h, req, strlen(req), &resp, &resp_len);
    pthread_join(th, NULL);
    int ok = (rc == TIKU_OK && resp != NULL && strstr(resp, "\"request_cancelled\"") != NULL);
    if (!ok) {
        fprintf(stderr, "expected request_cancelled, got rc=%d resp=%s\n", rc, resp ? resp : "null");
    }
    tiku_bytes_free(resp);
    tiku_runtime_free(h);
    return ok ? 0 : 4;
}
`
	cFile := filepath.Join(tmpDir, "cancel_harness.c")
	if err := os.WriteFile(cFile, []byte(cSource), 0600); err != nil {
		t.Fatal(err)
	}
	harnessBin := filepath.Join(tmpDir, "cancel_harness")
	ccCmd := exec.Command(cc, cFile, "-Iinclude", "-L"+tmpDir, "-ltiku", "-lpthread", "-Wl,-rpath,"+tmpDir, "-o", harnessBin)
	if out, err := ccCmd.CombinedOutput(); err != nil {
		t.Fatalf("编译取消测试程序失败: %v\n%s", err, out)
	}
	if out, err := exec.Command(harnessBin, upstream.BaseURL, upstream.CAFile).CombinedOutput(); err != nil {
		t.Fatalf("C-ABI pthread 取消测试失败: %v\n%s", err, out)
	}
}
